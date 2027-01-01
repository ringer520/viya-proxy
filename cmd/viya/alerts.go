package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"viya/internal/secretstore"
)

const (
	alertSettingsKey         = "alert_webhook"
	alertChannelsSettingsKey = "alert_channels_v2"
	alertChannelsAAD         = "viya:alert-channels:v2"
	alertTimeout             = 6 * time.Second
	alertRetries             = 2
	alertDebounce            = 10 * time.Minute
	maxAlertChannels         = 16
)

type alertEventMeta struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

var alertEventsCatalog = []alertEventMeta{
	{ID: "upstream", Label: "上游故障与恢复"},
	{ID: "caddy", Label: "Caddy 引擎异常"},
	{ID: "ddns", Label: "DDNS 更新失败"},
	{ID: "cert", Label: "证书即将过期/失败"},
	{ID: "disk", Label: "磁盘空间告警"},
	{ID: "auth", Label: "异常登录限流"},
}

var validAlertEventIDs = map[string]bool{
	"upstream": true,
	"caddy":    true,
	"ddns":     true,
	"cert":     true,
	"disk":     true,
	"auth":     true,
}

type alertChannelTypeSpec struct {
	required []string
	optional []string
	urlKeys  []string
	secrets  map[string]bool
}

var alertChannelSpecs = map[string]alertChannelTypeSpec{
	"webhook": {
		required: []string{"url"},
		urlKeys:  []string{"url"},
	},
	"feishu": {
		required: []string{"webhook_url"},
		optional: []string{"secret"},
		urlKeys:  []string{"webhook_url"},
		secrets:  map[string]bool{"secret": true},
	},
	"dingtalk": {
		required: []string{"webhook_url"},
		optional: []string{"secret"},
		urlKeys:  []string{"webhook_url"},
		secrets:  map[string]bool{"secret": true},
	},
	"wecom": {
		required: []string{"webhook_url"},
		urlKeys:  []string{"webhook_url"},
	},
	"telegram": {
		required: []string{"bot_token", "chat_id"},
		optional: []string{"api_base"},
		urlKeys:  []string{"api_base"},
		secrets:  map[string]bool{"bot_token": true},
	},
	"discord": {
		required: []string{"webhook_url"},
		urlKeys:  []string{"webhook_url"},
	},
	"bark": {
		required: []string{"server_url"},
		optional: []string{"device_key"},
		urlKeys:  []string{"server_url"},
		secrets:  map[string]bool{"device_key": true},
	},
	"ntfy": {
		required: []string{"url"},
		optional: []string{"token"},
		urlKeys:  []string{"url"},
		secrets:  map[string]bool{"token": true},
	},
	"gotify": {
		required: []string{"server_url", "app_token"},
		urlKeys:  []string{"server_url"},
		secrets:  map[string]bool{"app_token": true},
	},
}

type alertConfig struct {
	Enabled        bool   `json:"enabled"`
	WebhookURL     string `json:"webhook_url"`
	NotifyRecovery bool   `json:"notify_recovery"`
}

type alertChannel struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Type           string            `json:"type"`
	Enabled        bool              `json:"enabled"`
	NotifyRecovery bool              `json:"notify_recovery"`
	Events         []string          `json:"events"`
	Config         map[string]string `json:"config"`
}

type alertChannelView struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Type           string            `json:"type"`
	Enabled        bool              `json:"enabled"`
	NotifyRecovery bool              `json:"notify_recovery"`
	Events         []string          `json:"events"`
	Config         map[string]string `json:"config"`
	SecretSet      map[string]bool   `json:"secret_set"`
}

type sealedAlertChannels struct {
	Nonce string `json:"nonce"`
	Data  string `json:"data"`
}

func alertEventCategory(event string) string {
	switch {
	case strings.HasPrefix(event, "upstream_"):
		return "upstream"
	case strings.HasPrefix(event, "caddy_"):
		return "caddy"
	case strings.HasPrefix(event, "ddns_"):
		return "ddns"
	case strings.HasPrefix(event, "cert_"):
		return "cert"
	case strings.HasPrefix(event, "disk_"):
		return "disk"
	case strings.HasPrefix(event, "auth_"):
		return "auth"
	default:
		return "other"
	}
}

func channelSubscribesEvent(ch alertChannel, event string) bool {
	if !ch.Enabled {
		return false
	}
	if event == "upstream_up" || strings.HasPrefix(event, "upstream_up:") {
		if !ch.NotifyRecovery {
			return false
		}
	}
	if len(ch.Events) == 0 {
		return true
	}
	cat := alertEventCategory(event)
	for _, ev := range ch.Events {
		if ev == cat {
			return true
		}
	}
	return false
}

func newAlertChannelID() string {
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	return "ch-" + hex.EncodeToString(buf)
}

func (a *App) loadLegacyAlertConfig() alertConfig {
	if a.db == nil {
		return alertConfig{}
	}
	var raw string
	if err := a.db.QueryRow(`SELECT value FROM panel_settings WHERE key=?`, alertSettingsKey).Scan(&raw); err != nil {
		return alertConfig{}
	}
	var config alertConfig
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return alertConfig{}
	}
	return config
}

func (a *App) loadAlertChannels() []alertChannel {
	if a.db == nil {
		return []alertChannel{}
	}
	var raw string
	err := a.db.QueryRow(`SELECT value FROM panel_settings WHERE key=?`, alertChannelsSettingsKey).Scan(&raw)
	if err == nil && raw != "" {
		var env sealedAlertChannels
		if json.Unmarshal([]byte(raw), &env) == nil && env.Nonce != "" && env.Data != "" && len(a.masterKey) == 32 {
			nonce, nErr := base64.StdEncoding.DecodeString(env.Nonce)
			data, dErr := base64.StdEncoding.DecodeString(env.Data)
			if nErr == nil && dErr == nil {
				if plain, decErr := secretstore.Decrypt(a.masterKey, nonce, data, []byte(alertChannelsAAD)); decErr == nil {
					var channels []alertChannel
					if json.Unmarshal(plain, &channels) == nil {
						return channels
					}
				}
			}
		} else {
			var channels []alertChannel
			if json.Unmarshal([]byte(raw), &channels) == nil {
				return channels
			}
		}
	}
	// Seamless migration view from legacy single-webhook setting.
	legacy := a.loadLegacyAlertConfig()
	if strings.TrimSpace(legacy.WebhookURL) != "" {
		return []alertChannel{{
			ID:             "legacy-webhook",
			Name:           "默认 Webhook",
			Type:           "webhook",
			Enabled:        legacy.Enabled,
			NotifyRecovery: legacy.NotifyRecovery,
			Events:         []string{},
			Config:         map[string]string{"url": legacy.WebhookURL},
		}}
	}
	return []alertChannel{}
}

func (a *App) loadAlertConfig() alertConfig {
	channels := a.loadAlertChannels()
	var cfg alertConfig
	for _, ch := range channels {
		if ch.Enabled {
			cfg.Enabled = true
		}
		if ch.NotifyRecovery {
			cfg.NotifyRecovery = true
		}
		if cfg.WebhookURL == "" && ch.Type == "webhook" {
			cfg.WebhookURL = ch.Config["url"]
		}
	}
	return cfg
}

func (a *App) saveAlertChannels(channels []alertChannel) error {
	plain, err := json.Marshal(channels)
	if err != nil {
		return err
	}
	var encoded string
	if len(a.masterKey) == 32 {
		nonce, data, encErr := secretstore.Encrypt(a.masterKey, plain, []byte(alertChannelsAAD))
		if encErr != nil {
			return encErr
		}
		rawEnv, mErr := json.Marshal(sealedAlertChannels{
			Nonce: base64.StdEncoding.EncodeToString(nonce),
			Data:  base64.StdEncoding.EncodeToString(data),
		})
		if mErr != nil {
			return mErr
		}
		encoded = string(rawEnv)
	} else {
		encoded = string(plain)
	}
	_, err = a.db.Exec(`INSERT INTO panel_settings(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, alertChannelsSettingsKey, encoded)
	return err
}

func (a *App) saveAlertConfig(config alertConfig) error {
	encoded, err := json.Marshal(config)
	if err != nil {
		return err
	}
	_, err = a.db.Exec(`INSERT INTO panel_settings(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, alertSettingsKey, string(encoded))
	if err != nil {
		return err
	}
	if strings.TrimSpace(config.WebhookURL) == "" {
		return a.saveAlertChannels([]alertChannel{})
	}
	return a.saveAlertChannels([]alertChannel{{
		ID:             "legacy-webhook",
		Name:           "默认 Webhook",
		Type:           "webhook",
		Enabled:        config.Enabled,
		NotifyRecovery: config.NotifyRecovery,
		Events:         []string{},
		Config:         map[string]string{"url": config.WebhookURL},
	}})
}

func (a *App) notify(event, title, detail string) {
	channels := a.loadAlertChannels()
	if len(channels) == 0 {
		return
	}
	at := time.Now().Unix()
	for _, ch := range channels {
		if !channelSubscribesEvent(ch, event) {
			continue
		}
		if !a.alertAllowed(ch.ID + "|" + event) {
			continue
		}
		channelCopy := ch
		go a.deliverChannelAlert(channelCopy, event, title, detail, at)
	}
}

func (a *App) alertAllowed(key string) bool {
	now := time.Now()
	a.alertMu.Lock()
	defer a.alertMu.Unlock()
	if a.alertLast == nil {
		a.alertLast = make(map[string]time.Time)
	}
	if last, ok := a.alertLast[key]; ok && now.Sub(last) < alertDebounce {
		return false
	}
	if len(a.alertLast) > 1000 {
		for k, at := range a.alertLast {
			if now.Sub(at) >= alertDebounce {
				delete(a.alertLast, k)
			}
		}
	}
	a.alertLast[key] = now
	return true
}

func hmacSHA256Base64(key, message string) string {
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(message))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func buildChannelRequest(ctx context.Context, ch alertChannel, event, title, detail string, at int64) (*http.Request, error) {
	text := fmt.Sprintf("[%s]\n%s", title, detail)
	var targetURL string
	var body []byte
	headers := map[string]string{"Content-Type": "application/json", "User-Agent": "Viya-Alerts/2"}

	switch ch.Type {
	case "webhook":
		targetURL = strings.TrimSpace(ch.Config["url"])
		body, _ = json.Marshal(map[string]any{
			"source": "viya",
			"event":  event,
			"title":  title,
			"detail": detail,
			"at":     at,
		})
	case "feishu":
		targetURL = strings.TrimSpace(ch.Config["webhook_url"])
		payload := map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": text},
		}
		if secret := strings.TrimSpace(ch.Config["secret"]); secret != "" {
			ts := strconv.FormatInt(at, 10)
			payload["timestamp"] = ts
			payload["sign"] = hmacSHA256Base64(ts+"\n"+secret, "")
		}
		body, _ = json.Marshal(payload)
	case "dingtalk":
		targetURL = strings.TrimSpace(ch.Config["webhook_url"])
		if secret := strings.TrimSpace(ch.Config["secret"]); secret != "" {
			tsMs := strconv.FormatInt(at*1000, 10)
			sign := hmacSHA256Base64(secret, tsMs+"\n"+secret)
			sep := "?"
			if strings.Contains(targetURL, "?") {
				sep = "&"
			}
			targetURL = targetURL + sep + "timestamp=" + url.QueryEscape(tsMs) + "&sign=" + url.QueryEscape(sign)
		}
		body, _ = json.Marshal(map[string]any{
			"msgtype": "markdown",
			"markdown": map[string]string{
				"title": title,
				"text":  "### " + title + "\n\n" + detail,
			},
		})
	case "wecom":
		targetURL = strings.TrimSpace(ch.Config["webhook_url"])
		body, _ = json.Marshal(map[string]any{
			"msgtype":  "markdown",
			"markdown": map[string]string{"content": "**" + title + "**\n" + detail},
		})
	case "telegram":
		base := strings.TrimRight(strings.TrimSpace(ch.Config["api_base"]), "/")
		if base == "" {
			base = "https://api.telegram.org"
		}
		token := strings.TrimSpace(ch.Config["bot_token"])
		targetURL = base + "/bot" + token + "/sendMessage"
		body, _ = json.Marshal(map[string]any{
			"chat_id": strings.TrimSpace(ch.Config["chat_id"]),
			"text":    text,
		})
	case "discord":
		targetURL = strings.TrimSpace(ch.Config["webhook_url"])
		body, _ = json.Marshal(map[string]any{
			"content": "**" + title + "**\n" + detail,
		})
	case "bark":
		server := strings.TrimRight(strings.TrimSpace(ch.Config["server_url"]), "/")
		if key := strings.TrimSpace(ch.Config["device_key"]); key != "" && !strings.HasSuffix(server, "/"+key) {
			server = server + "/" + key
		}
		targetURL = server
		body, _ = json.Marshal(map[string]any{
			"title": title,
			"body":  detail,
			"group": "Viya",
		})
	case "ntfy":
		targetURL = strings.TrimSpace(ch.Config["url"])
		headers["Content-Type"] = "text/plain; charset=utf-8"
		headers["Title"] = title
		if tok := strings.TrimSpace(ch.Config["token"]); tok != "" {
			headers["Authorization"] = "Bearer " + tok
		}
		body = []byte(detail)
	case "gotify":
		base := strings.TrimRight(strings.TrimSpace(ch.Config["server_url"]), "/")
		targetURL = base + "/message?token=" + url.QueryEscape(strings.TrimSpace(ch.Config["app_token"]))
		body, _ = json.Marshal(map[string]any{
			"title":    title,
			"message":  detail,
			"priority": 5,
		})
	default:
		return nil, errors.New("不支持的通知渠道类型")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req, nil
}

func (a *App) deliverChannelAlert(ch alertChannel, event, title, detail string, at int64) {
	for attempt := 0; attempt <= alertRetries; attempt++ {
		err := a.deliverChannelOnce(context.Background(), ch, event, title, detail, at)
		if err == nil {
			return
		}
		if attempt == alertRetries {
			slog.Warn("deliver alert", "channel", ch.Name, "type", ch.Type, "error", err, "event", event)
			return
		}
		time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
	}
}

func (a *App) deliverChannelOnce(ctx context.Context, ch alertChannel, event, title, detail string, at int64) error {
	reqCtx, cancel := context.WithTimeout(ctx, alertTimeout)
	defer cancel()
	req, err := buildChannelRequest(reqCtx, ch, event, title, detail, at)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: alertTimeout}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return errors.New("通知服务端返回状态 " + res.Status)
	}
	return nil
}

func validWebhookURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLinkLocalUnicast() {
		return false
	}
	return host != "169.254.169.254" && host != "metadata.google.internal"
}

func (a *App) validAlertWebhookURL(raw string) bool {
	if !validWebhookURL(raw) {
		return false
	}
	if a.adminListen == "" {
		return true
	}
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	adminHost, adminPort, splitErr := net.SplitHostPort(a.adminListen)
	if splitErr != nil || adminPort == "" {
		return true
	}
	reqPort := parsed.Port()
	if reqPort == "" {
		if parsed.Scheme == "https" {
			reqPort = "443"
		} else {
			reqPort = "80"
		}
	}
	if reqPort != adminPort {
		return true
	}
	reqHost := parsed.Hostname()
	if ip := net.ParseIP(reqHost); ip != nil && ip.IsLoopback() {
		return false
	}
	return !strings.EqualFold(reqHost, "localhost") && !strings.EqualFold(reqHost, adminHost)
}

func redactWebhookURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host + "/..."
}

func toAlertChannelView(ch alertChannel, viewer bool) alertChannelView {
	spec := alertChannelSpecs[ch.Type]
	cfg := make(map[string]string, len(ch.Config))
	secretSet := make(map[string]bool)
	for k, v := range ch.Config {
		if spec.secrets[k] {
			secretSet[k] = strings.TrimSpace(v) != ""
			cfg[k] = ""
			continue
		}
		if viewer {
			isURL := false
			for _, uk := range spec.urlKeys {
				if uk == k {
					isURL = true
					break
				}
			}
			if isURL {
				cfg[k] = redactWebhookURL(v)
				continue
			}
		}
		cfg[k] = v
	}
	events := ch.Events
	if events == nil {
		events = []string{}
	}
	return alertChannelView{
		ID:             ch.ID,
		Name:           ch.Name,
		Type:           ch.Type,
		Enabled:        ch.Enabled,
		NotifyRecovery: ch.NotifyRecovery,
		Events:         events,
		Config:         cfg,
		SecretSet:      secretSet,
	}
}

func (a *App) getAlertSettings(w http.ResponseWriter, r *http.Request) {
	viewer := false
	if session, ok := r.Context().Value(sessionContextKey{}).(sessionContext); ok && isViewerRole(session.role) {
		viewer = true
	}
	channels := a.loadAlertChannels()
	views := make([]alertChannelView, 0, len(channels))
	anyEnabled := false
	anyRecovery := false
	legacyURL := ""
	for _, ch := range channels {
		if ch.Enabled {
			anyEnabled = true
		}
		if ch.NotifyRecovery {
			anyRecovery = true
		}
		if legacyURL == "" && ch.Type == "webhook" {
			legacyURL = ch.Config["url"]
			if viewer && legacyURL != "" {
				legacyURL = redactWebhookURL(legacyURL)
			}
		}
		views = append(views, toAlertChannelView(ch, viewer))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"channels":        views,
		"events_catalog":  alertEventsCatalog,
		"enabled":         anyEnabled,
		"webhook_url":     legacyURL,
		"notify_recovery": anyRecovery,
	})
}

func (a *App) updateAlertSettings(w http.ResponseWriter, r *http.Request) {
	var rawMap map[string]json.RawMessage
	if err := decodeJSONBody(w, r, &rawMap); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	if _, hasChannels := rawMap["channels"]; hasChannels {
		var incoming []alertChannel
		if err := json.Unmarshal(rawMap["channels"], &incoming); err != nil {
			fail(w, http.StatusBadRequest, errors.New("通知渠道配置格式无效"))
			return
		}
		if len(incoming) > maxAlertChannels {
			fail(w, http.StatusBadRequest, errors.New("通知渠道数量超出上限（最多 16 个）"))
			return
		}
		existing := make(map[string]alertChannel)
		for _, ch := range a.loadAlertChannels() {
			existing[ch.ID] = ch
		}
		seenIDs := make(map[string]bool)
		cleaned := make([]alertChannel, 0, len(incoming))
		for _, ch := range incoming {
			ch.Type = strings.ToLower(strings.TrimSpace(ch.Type))
			spec, ok := alertChannelSpecs[ch.Type]
			if !ok {
				fail(w, http.StatusBadRequest, errors.New("不支持的通知渠道类型"))
				return
			}
			ch.Name = strings.TrimSpace(ch.Name)
			if ch.Name == "" || len(ch.Name) > 80 {
				fail(w, http.StatusBadRequest, errors.New("渠道名称需为 1-80 个字符"))
				return
			}
			ch.ID = strings.TrimSpace(ch.ID)
			if ch.ID == "" {
				ch.ID = newAlertChannelID()
			}
			if seenIDs[ch.ID] {
				fail(w, http.StatusBadRequest, errors.New("存在重复的通知渠道 ID"))
				return
			}
			seenIDs[ch.ID] = true

			allowedKeys := make(map[string]bool)
			for _, k := range spec.required {
				allowedKeys[k] = true
			}
			for _, k := range spec.optional {
				allowedKeys[k] = true
			}
			mergedCfg := make(map[string]string)
			prev, hasPrev := existing[ch.ID]
			for k, v := range ch.Config {
				if !allowedKeys[k] {
					continue
				}
				v = strings.TrimSpace(v)
				if len(v) > 2048 {
					fail(w, http.StatusBadRequest, errors.New("渠道配置字段过长"))
					return
				}
				if v != "" {
					mergedCfg[k] = v
				}
			}
			// Preserve existing secret values when omitted or blank on update.
			if hasPrev && prev.Type == ch.Type {
				for secretKey := range spec.secrets {
					if mergedCfg[secretKey] == "" && prev.Config[secretKey] != "" {
						mergedCfg[secretKey] = prev.Config[secretKey]
					}
				}
			}
			for _, reqKey := range spec.required {
				if mergedCfg[reqKey] == "" {
					fail(w, http.StatusBadRequest, errors.New("请填写通知渠道的全部必填项"))
					return
				}
			}
			for _, uk := range spec.urlKeys {
				if u := mergedCfg[uk]; u != "" && !a.validAlertWebhookURL(u) {
					fail(w, http.StatusBadRequest, errors.New("通知地址必须是有效的 http 或 https 地址"))
					return
				}
			}
			cleanEvents := []string{}
			evSeen := make(map[string]bool)
			for _, ev := range ch.Events {
				ev = strings.TrimSpace(ev)
				if ev == "" {
					continue
				}
				if !validAlertEventIDs[ev] {
					fail(w, http.StatusBadRequest, errors.New("包含无效的通知事件类型"))
					return
				}
				if !evSeen[ev] {
					evSeen[ev] = true
					cleanEvents = append(cleanEvents, ev)
				}
			}
			ch.Events = cleanEvents
			ch.Config = mergedCfg
			cleaned = append(cleaned, ch)
		}
		if err := a.saveAlertChannels(cleaned); err != nil {
			slog.Error("save alert channels", "error", err)
			fail(w, http.StatusInternalServerError, errors.New("无法保存告警设置"))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	// Legacy single-webhook request format compatibility.
	rawBytes, _ := json.Marshal(rawMap)
	var input alertConfig
	if err := json.Unmarshal(rawBytes, &input); err != nil {
		fail(w, http.StatusBadRequest, errors.New("告警设置格式无效"))
		return
	}
	input.WebhookURL = strings.TrimSpace(input.WebhookURL)
	if input.Enabled && !a.validAlertWebhookURL(input.WebhookURL) {
		fail(w, http.StatusBadRequest, errors.New("Webhook 必须是 http 或 https 地址"))
		return
	}
	if input.WebhookURL != "" && !a.validAlertWebhookURL(input.WebhookURL) {
		fail(w, http.StatusBadRequest, errors.New("Webhook 必须是 http 或 https 地址"))
		return
	}
	if err := a.saveAlertConfig(input); err != nil {
		slog.Error("save alert settings", "error", err)
		fail(w, http.StatusInternalServerError, errors.New("无法保存告警设置"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) testAlertSettings(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ChannelID string `json:"channel_id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input)
	}
	channels := a.loadAlertChannels()
	targets := []alertChannel{}
	for _, ch := range channels {
		if input.ChannelID != "" {
			if ch.ID == input.ChannelID {
				targets = append(targets, ch)
				break
			}
			continue
		}
		if ch.Enabled {
			targets = append(targets, ch)
		}
	}
	if len(targets) == 0 {
		fail(w, http.StatusBadRequest, errors.New("请先启用至少一个通知渠道"))
		return
	}
	type testResult struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
	results := make([]testResult, 0, len(targets))
	anyOK := false
	at := time.Now().Unix()
	for _, ch := range targets {
		err := a.deliverChannelOnce(r.Context(), ch, "test", "Viya 测试通知", "如果你收到这条消息，说明告警通道已接通。", at)
		if err != nil {
			results = append(results, testResult{ID: ch.ID, Name: ch.Name, OK: false, Error: err.Error()})
			continue
		}
		anyOK = true
		results = append(results, testResult{ID: ch.ID, Name: ch.Name, OK: true})
	}
	if !anyOK {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "测试通知发送失败", "results": results})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "results": results})
}

func (a *App) checkExpiringCertAlerts(ctx context.Context) {
	if a == nil || a.db == nil || ctx.Err() != nil {
		return
	}
	items, err := a.collectExpiringCerts(ctx, 7)
	if err != nil {
		return
	}
	for _, item := range items {
		event := "cert_expiring:" + item.Domain
		title := "SSL 证书即将过期"
		detail := fmt.Sprintf("域名 %s 的证书将在 %d 天后到期（%s）。", item.Domain, item.DaysLeft, item.NotAfter)
		if item.Expired {
			title = "SSL 证书已过期"
			detail = fmt.Sprintf("域名 %s 的证书已于 %s 过期，请尽快续期或检查 DNS 验证。", item.Domain, item.NotAfter)
		}
		a.notify(event, title, detail)
	}
}
