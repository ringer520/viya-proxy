package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"viya/internal/secretstore"
)

type DNSProvider struct {
	CheckStatus    string `json:"check_status,omitempty"`
	CheckMessage   string `json:"check_message,omitempty"`
	CheckedAt      int64  `json:"checked_at,omitempty"`
	ID             int64  `json:"id"`
	Name           string `json:"name"`
	ProviderType   string `json:"provider_type"`
	HasCredentials bool   `json:"has_credentials"`
}

type dnsProviderInput struct {
	Name        string            `json:"name"`
	Provider    string            `json:"provider_type"`
	Credentials map[string]string `json:"credentials"`
}

var providerFields = map[string][]string{
	"cloudflare":   {"api_token"},
	"tencentcloud": {"secret_id", "secret_key"},
	"alidns":       {"access_key_id", "access_key_secret"},
	"huaweicloud":  {"access_key_id", "secret_access_key"},
	"godaddy":      {"api_token"},
	"namecheap":    {"api_key", "user"},
	"digitalocean": {"auth_token"},
	"vultr":        {"api_token"},
	"duckdns":      {"api_token"},
	"porkbun":      {"api_key", "api_secret_key"},
	"hetzner":      {"api_token"},
}

func (a *App) listDNSProviders(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,name,provider_type,length(credentials_ciphertext)>0 FROM dns_providers ORDER BY name`)
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法读取 DNS 凭据"))
		return
	}
	defer rows.Close()
	providers := []DNSProvider{}
	for rows.Next() {
		var p DNSProvider
		if err := rows.Scan(&p.ID, &p.Name, &p.ProviderType, &p.HasCredentials); err != nil {
			fail(w, http.StatusInternalServerError, errors.New("无法读取 DNS 凭据"))
			return
		}
		providers = append(providers, p)
	}
	if err := rows.Err(); err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法读取 DNS 凭据"))
		return
	}
	rows.Close()
	checks, checkErr := a.db.QueryContext(r.Context(), `SELECT provider_id,status,message,checked_at FROM provider_checks`)
	if checkErr == nil {
		for checks.Next() {
			var id, at int64
			var status, message string
			if checks.Scan(&id, &status, &message, &at) == nil {
				for i := range providers {
					if providers[i].ID == id {
						providers[i].CheckStatus = status
						providers[i].CheckMessage = message
						providers[i].CheckedAt = at
					}
				}
			}
		}
		checks.Close()
	}
	writeJSON(w, http.StatusOK, providers)
}

func (a *App) createDNSProvider(w http.ResponseWriter, r *http.Request) {
	var input dnsProviderInput
	if err := decodeDNSProvider(w, r, &input); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	if err := validateDNSProvider(&input); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法保存 DNS 凭据"))
		return
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(r.Context(), `INSERT INTO dns_providers(name,provider_type,credentials_ciphertext,credentials_nonce) VALUES(?,?,x'',x'')`, input.Name, input.Provider)
	if err != nil {
		fail(w, http.StatusConflict, errors.New("DNS 凭据保存失败"))
		return
	}
	id, err := result.LastInsertId()
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法保存 DNS 凭据"))
		return
	}
	if err := a.storeProviderCredentials(r, tx, id, input.Credentials); err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法加密 DNS 凭据"))
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法保存 DNS 凭据"))
		return
	}
	writeJSON(w, http.StatusCreated, DNSProvider{ID: id, Name: input.Name, ProviderType: input.Provider, HasCredentials: true})
}

func (a *App) updateDNSProvider(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		fail(w, http.StatusBadRequest, errors.New("DNS 凭据 ID 无效"))
		return
	}
	var input dnsProviderInput
	if err := decodeDNSProvider(w, r, &input); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	if err := validateDNSProvider(&input); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	// Preserve listenerMu -> ddnsMu -> mu order so provider_type checks stay
	// synchronized with concurrent DDNS record creation/updates.
	a.ddnsMu.Lock()
	defer a.ddnsMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	var currentType string
	if err := a.db.QueryRowContext(r.Context(), `SELECT provider_type FROM dns_providers WHERE id=?`, id).Scan(&currentType); err != nil {
		fail(w, http.StatusNotFound, errors.New("DNS 凭据不存在"))
		return
	}
	if currentType != input.Provider {
		var references int
		if err := a.db.QueryRowContext(r.Context(), `SELECT (SELECT COUNT(*) FROM proxy_hosts WHERE dns_provider_id=?)+(SELECT COUNT(*) FROM managed_certificates WHERE dns_provider_id=?)+(SELECT COUNT(*) FROM ddns_records WHERE dns_provider_id=?)`, id, id, id).Scan(&references); err != nil {
			fail(w, 500, errors.New("无法检查 DNS 凭据引用"))
			return
		}
		if references > 0 {
			fail(w, http.StatusConflict, errors.New("该凭据仍被站点或 DDNS 记录使用，不能更改类型"))
			return
		}
	}
	var proxyHostReferences int
	if err := a.db.QueryRowContext(r.Context(), `SELECT (SELECT COUNT(*) FROM proxy_hosts WHERE dns_provider_id=?)+(SELECT COUNT(*) FROM managed_certificates WHERE dns_provider_id=?)`, id, id).Scan(&proxyHostReferences); err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法检查站点引用"))
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法更新 DNS 凭据"))
		return
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(r.Context(), `UPDATE dns_providers SET name=?,provider_type=?,updated_at=CURRENT_TIMESTAMP WHERE id=?`, input.Name, input.Provider, id)
	if err != nil {
		fail(w, http.StatusConflict, errors.New("DNS 凭据更新失败"))
		return
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		fail(w, http.StatusNotFound, errors.New("DNS 凭据不存在"))
		return
	}
	if err := a.storeProviderCredentials(r, tx, id, input.Credentials); err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法加密 DNS 凭据"))
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法更新 DNS 凭据"))
		return
	}
	_, _ = a.db.ExecContext(r.Context(), `DELETE FROM provider_checks WHERE provider_id=?`, id)
	if proxyHostReferences > 0 {
		if err := a.applyLocked(r.Context()); err != nil {
			fail(w, http.StatusBadGateway, errors.New("DNS 凭据已保存，但 Caddy 未能重新加载，请重试应用配置"))
			return
		}
	}
	writeJSON(w, http.StatusOK, DNSProvider{ID: id, Name: input.Name, ProviderType: input.Provider, HasCredentials: true})
}

func (a *App) deleteDNSProvider(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		fail(w, http.StatusBadRequest, errors.New("DNS 凭据 ID 无效"))
		return
	}
	// Preserve listenerMu -> ddnsMu -> mu order so provider_type checks stay
	// synchronized with concurrent DDNS record creation/updates.
	a.ddnsMu.Lock()
	defer a.ddnsMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	var references int
	if err := a.db.QueryRowContext(r.Context(), `SELECT (SELECT COUNT(*) FROM proxy_hosts WHERE dns_provider_id=?)+(SELECT COUNT(*) FROM managed_certificates WHERE dns_provider_id=?)+(SELECT COUNT(*) FROM ddns_records WHERE dns_provider_id=?)`, id, id, id).Scan(&references); err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法检查 DNS 凭据引用"))
		return
	}
	if references > 0 {
		refs, err := a.providerReferences(r.Context(), id)
		if err != nil {
			fail(w, 500, err)
			return
		}
		writeJSON(w, 409, map[string]any{"error": "此凭据仍在使用，请先修改关联资源后再删除", "references": refs})
		return
	}
	result, err := a.db.ExecContext(r.Context(), `DELETE FROM dns_providers WHERE id=?`, id)
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法删除 DNS 凭据"))
		return
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		fail(w, http.StatusNotFound, errors.New("DNS 凭据不存在"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) loadDNSProvider(ctx context.Context, id int64) (string, map[string]string, error) {
	var providerType string
	var ciphertext, nonce []byte
	var keyVersion int
	if err := a.db.QueryRowContext(ctx, `SELECT provider_type,credentials_ciphertext,credentials_nonce,key_version FROM dns_providers WHERE id=?`, id).Scan(&providerType, &ciphertext, &nonce, &keyVersion); err != nil {
		return "", nil, errors.New("DNS 凭据不可用")
	}
	if keyVersion != 1 {
		return "", nil, errors.New("不支持的凭据密钥版本")
	}
	plaintext, err := secretstore.Decrypt(a.masterKey, nonce, ciphertext, []byte(fmt.Sprintf("viya:dns-provider:%d:v1", id)))
	if err != nil {
		return "", nil, errors.New("DNS 凭据无法解密")
	}
	defer func() {
		for i := range plaintext {
			plaintext[i] = 0
		}
	}()
	var credentials map[string]string
	if err := json.Unmarshal(plaintext, &credentials); err != nil {
		return "", nil, errors.New("DNS 凭据无效")
	}
	return providerType, credentials, nil
}

func decodeDNSProvider(w http.ResponseWriter, r *http.Request, input *dnsProviderInput) error {
	defer r.Body.Close()
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(input); err != nil {
		return errors.New("DNS 凭据请求无效")
	}
	return nil
}

func validateDNSProvider(input *dnsProviderInput) error {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 100 {
		return errors.New("DNS 凭据名称需为 1-100 个字符")
	}
	required, ok := providerFields[input.Provider]
	if !ok {
		return errors.New("不支持的 DNS 服务商类型")
	}
	if len(input.Credentials) > 8 {
		return errors.New("凭据字段过多")
	}
	allowed := make(map[string]bool, len(required)+1)
	for _, key := range required {
		allowed[key] = true
	}
	if input.Provider == "alidns" || input.Provider == "huaweicloud" {
		allowed["region_id"] = true
	}
	for key, value := range input.Credentials {
		if !allowed[key] || len(value) > 4096 {
			return fmt.Errorf("invalid credential field %q", key)
		}
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			delete(input.Credentials, key)
			continue
		}
		input.Credentials[key] = trimmed
	}
	for _, key := range required {
		if strings.TrimSpace(input.Credentials[key]) == "" {
			return fmt.Errorf("credential field %q is required", key)
		}
	}
	return nil
}

func (a *App) storeProviderCredentials(r *http.Request, tx *sql.Tx, id int64, credentials map[string]string) error {
	plaintext, err := json.Marshal(credentials)
	if err != nil {
		return err
	}
	aad := []byte(fmt.Sprintf("viya:dns-provider:%d:v1", id))
	nonce, ciphertext, err := secretstore.Encrypt(a.masterKey, plaintext, aad)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(r.Context(), `UPDATE dns_providers SET credentials_ciphertext=?,credentials_nonce=?,key_version=1 WHERE id=?`, ciphertext, nonce, id)
	return err
}
