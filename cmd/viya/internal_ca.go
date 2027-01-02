package main

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxInternalCARootSize = 256 << 10

func (a *App) internalCARootPath() string {
	candidates := []string{
		filepath.Join(env("XDG_DATA_HOME", filepath.Join(env("HOME", a.dataDir), ".local", "share")), "caddy", "pki", "authorities", "local", "root.crt"),
		filepath.Join(a.dataDir, ".local", "share", "caddy", "pki", "authorities", "local", "root.crt"),
	}
	if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
		candidates = append(candidates, filepath.Join(cfgDir, "Caddy", "pki", "authorities", "local", "root.crt"))
	}
	seen := map[string]bool{}
	for _, candidate := range candidates {
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		info, err := os.Lstat(candidate)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxInternalCARootSize {
			continue
		}
		return candidate
	}
	return ""
}

func readVerifiedRootCertPEM(path string) ([]byte, *x509.Certificate, error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxInternalCARootSize {
		return nil, nil, errors.New("未找到可用的内部 CA 根证书")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, errors.New("无法读取内部 CA 根证书")
	}
	var block *pem.Block
	rest := raw
	for {
		block, rest = pem.Decode(rest)
		if block == nil {
			return nil, nil, errors.New("内部 CA 根证书格式无效")
		}
		if strings.Contains(block.Type, "PRIVATE KEY") {
			return nil, nil, errors.New("拒绝输出包含私钥的证书文件")
		}
		if block.Type == "CERTIFICATE" {
			break
		}
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, errors.New("内部 CA 根证书解析失败")
	}
	return pem.EncodeToMemory(block), cert, nil
}

func formatFingerprintSHA256(der []byte) string {
	sum := sha256.Sum256(der)
	hexStr := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, len(hexStr)/2)
	for i := 0; i < len(hexStr); i += 2 {
		parts = append(parts, hexStr[i:i+2])
	}
	return strings.Join(parts, ":")
}

func (a *App) internalCADomains(r *http.Request) []string {
	seen := map[string]bool{}
	domains := []string{}
	for _, query := range []string{
		`SELECT DISTINCT domain FROM proxy_hosts WHERE tls_mode='internal' ORDER BY domain`,
		`SELECT DISTINCT domain FROM managed_certificates WHERE method='internal' ORDER BY domain`,
	} {
		rows, err := a.db.QueryContext(r.Context(), query)
		if err != nil {
			continue
		}
		for rows.Next() {
			var d string
			if rows.Scan(&d) == nil && d != "" && !seen[d] {
				seen[d] = true
				domains = append(domains, d)
			}
		}
		rows.Close()
	}
	return domains
}

func (a *App) getInternalCAInfo(w http.ResponseWriter, r *http.Request) {
	domains := a.internalCADomains(r)
	path := a.internalCARootPath()
	if path == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"available":        false,
			"internal_domains": domains,
		})
		return
	}
	_, cert, err := readVerifiedRootCertPEM(path)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"available":        false,
			"internal_domains": domains,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available":          true,
		"subject":            cert.Subject.String(),
		"issuer":             cert.Issuer.String(),
		"serial":             cert.SerialNumber.String(),
		"not_before":         cert.NotBefore.UTC().Format(time.RFC3339),
		"not_after":          cert.NotAfter.UTC().Format(time.RFC3339),
		"sha256_fingerprint": formatFingerprintSHA256(cert.Raw),
		"internal_domains":   domains,
	})
}

func (a *App) downloadInternalCARootCert(w http.ResponseWriter, _ *http.Request) {
	path := a.internalCARootPath()
	if path == "" {
		fail(w, http.StatusNotFound, errors.New("未找到可用的内部 CA 根证书"))
		return
	}
	certPEM, _, err := readVerifiedRootCertPEM(path)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="viya-local-root-ca.crt"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(certPEM)
}
