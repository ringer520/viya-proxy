package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

type effectiveConfigSummary struct {
	Listeners   int `json:"listeners"`
	Sites       int `json:"sites"`
	Layer4Rules int `json:"layer4_rules"`
	TLSPolicies int `json:"tls_policies"`
}

func redactEffectiveConfigValue(v any, parentKey string) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if parentKey == "provider" && k != "name" {
				out[k] = "[REDACTED]"
				continue
			}
			out[k] = redactEffectiveConfigValue(val, k)
		}
		if parentKey == "dns" {
			if prov, ok := out["provider"].(map[string]any); ok {
				redacted := make(map[string]any, len(prov))
				for pk, pv := range prov {
					if pk == "name" {
						redacted[pk] = pv
					} else {
						redacted[pk] = "[REDACTED]"
					}
				}
				out["provider"] = redacted
			}
		}
		if parentKey == "http_basic" {
			if accounts, ok := out["accounts"].([]any); ok {
				for _, item := range accounts {
					if acc, ok := item.(map[string]any); ok {
						if _, hasPwd := acc["password"]; hasPwd {
							acc["password"] = "[REDACTED]"
						}
					}
				}
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			if parentKey == "load_files" {
				if m, ok := item.(map[string]any); ok {
					copyMap := make(map[string]any, len(m))
					for mk, mv := range m {
						if mk == "key" {
							copyMap[mk] = "[REDACTED]"
						} else {
							copyMap[mk] = mv
						}
					}
					out[i] = copyMap
					continue
				}
			}
			out[i] = redactEffectiveConfigValue(item, parentKey)
		}
		return out
	default:
		return v
	}
}

func summarizeEffectiveConfig(doc map[string]any) effectiveConfigSummary {
	var summary effectiveConfigSummary
	apps, _ := doc["apps"].(map[string]any)
	if httpApp, ok := apps["http"].(map[string]any); ok {
		if servers, ok := httpApp["servers"].(map[string]any); ok {
			summary.Listeners = len(servers)
			for _, srv := range servers {
				if sm, ok := srv.(map[string]any); ok {
					if routes, ok := sm["routes"].([]any); ok {
						for _, rt := range routes {
							if rm, ok := rt.(map[string]any); ok {
								if matches, ok := rm["match"].([]any); ok && len(matches) > 0 {
									if mm, ok := matches[0].(map[string]any); ok {
										if _, hasHost := mm["host"]; hasHost {
											if _, hasRemote := mm["remote_ip"]; !hasRemote {
												if _, hasNot := mm["not"]; !hasNot {
													if handlers, ok := rm["handle"].([]any); ok && len(handlers) > 0 {
														if hm, ok := handlers[0].(map[string]any); ok && hm["handler"] != "vars" {
															summary.Sites++
														}
													}
												}
											}
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if l4App, ok := apps["layer4"].(map[string]any); ok {
		if servers, ok := l4App["servers"].(map[string]any); ok {
			summary.Layer4Rules = len(servers)
		}
	}
	if tlsApp, ok := apps["tls"].(map[string]any); ok {
		if auto, ok := tlsApp["automation"].(map[string]any); ok {
			if policies, ok := auto["policies"].([]any); ok {
				summary.TLSPolicies = len(policies)
			}
		}
	}
	return summary
}

func (a *App) effectiveConfigPreview(w http.ResponseWriter, r *http.Request) {
	raw, err := a.compileConfig(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法编译当前生效配置"))
		return
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法解析编译后的配置"))
		return
	}
	redacted := redactEffectiveConfigValue(doc, "").(map[string]any)
	pretty, err := json.MarshalIndent(redacted, "", "  ")
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法格式化生效配置"))
		return
	}
	sum := sha256.Sum256(raw)
	writeJSON(w, http.StatusOK, map[string]any{
		"json":    string(pretty),
		"hash":    hex.EncodeToString(sum[:]),
		"summary": summarizeEffectiveConfig(doc),
	})
}

type diffFieldChange struct {
	Field   string `json:"field"`
	Current string `json:"current"`
	Target  string `json:"target"`
}

type diffModifiedItem struct {
	Key     string            `json:"key"`
	Label   string            `json:"label"`
	Changes []diffFieldChange `json:"changes"`
}

type diffSection struct {
	Table    string             `json:"table"`
	Label    string             `json:"label"`
	Added    []string           `json:"added"`
	Modified []diffModifiedItem `json:"modified"`
	Removed  []string           `json:"removed"`
}

type diffSummary struct {
	Added    int `json:"added"`
	Modified int `json:"modified"`
	Removed  int `json:"removed"`
}

var diffIgnoredColumns = map[string]bool{
	"id":                     true,
	"version":                true,
	"created_at":             true,
	"updated_at":             true,
	"last_run_at":            true,
	"next_run_at":            true,
	"last_ip":                true,
	"last_error":             true,
	"last_changed_at":        true,
	"last_success_at":        true,
	"last_status":            true,
	"last_stage":             true,
	"progress":               true,
	"progress_message":       true,
	"progress_attempt":       true,
	"basic_auth_hash":        true,
	"credentials_ciphertext": true,
	"credentials_nonce":      true,
	"key_path":               true,
	"cert_path":              true,
	"key_version":            true,
}

var diffSecretSettingsKeys = map[string]bool{
	alertChannelsSettingsKey: true,
	alertSettingsKey:         true,
}

var diffTableLabels = map[string]string{
	"proxy_hosts":          "Web 站点",
	"layer4_rules":         "端口转发",
	"managed_certificates": "托管证书",
	"ddns_records":         "DDNS 任务",
	"ip_bans":              "IP 封禁",
	"dns_providers":        "DNS 凭据",
	"custom_certificates":  "自定义证书",
	"panel_settings":       "面板与监听设置",
}

func tableDumpToMap(tables []tableDump, name string) (map[string]map[string]string, map[string]string) {
	rows := make(map[string]map[string]string)
	labels := make(map[string]string)
	for _, tbl := range tables {
		if tbl.Name != name {
			continue
		}
		for idx, row := range tbl.Rows {
			rec := make(map[string]string, len(tbl.Columns))
			for i, col := range tbl.Columns {
				if i >= len(row) {
					continue
				}
				if diffIgnoredColumns[col] {
					continue
				}
				if row[i].Type == "null" {
					rec[col] = ""
				} else {
					rec[col] = row[i].Value
				}
			}
			key, label := diffRowIdentity(name, rec, idx)
			if name == "panel_settings" && diffSecretSettingsKeys[rec["key"]] {
				if strings.TrimSpace(rec["value"]) != "" {
					rec["value"] = "[REDACTED:" + shortStringHash(rec["value"]) + "]"
				}
			}
			rows[key] = rec
			labels[key] = label
		}
		break
	}
	return rows, labels
}

func shortStringHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:4])
}

func diffRowIdentity(table string, rec map[string]string, idx int) (key, label string) {
	switch table {
	case "proxy_hosts":
		listener := rec["listener_id"]
		domain := rec["domain"]
		path := rec["path"]
		if path == "" {
			path = "/"
		}
		key = listener + "|" + domain + "|" + path
		label = domain
		if path != "/" {
			label += path
		}
		if listener != "" {
			label += " (" + listener + ")"
		}
	case "layer4_rules":
		key = rec["protocol"] + "|" + rec["listen_address"] + ":" + rec["listen_port"]
		label = strings.ToUpper(rec["protocol"]) + " " + rec["listen_address"] + ":" + rec["listen_port"]
		if rec["name"] != "" {
			label = rec["name"] + " · " + label
		}
	case "managed_certificates":
		key = rec["domain"]
		label = rec["domain"]
	case "ddns_records":
		key = rec["zone"] + "|" + rec["record_name"] + "|" + rec["record_type"]
		label = rec["record_name"] + "." + rec["zone"] + " (" + rec["record_type"] + ")"
	case "ip_bans":
		key = rec["domain"] + "|" + rec["ip"]
		label = rec["domain"] + " · " + rec["ip"]
	case "dns_providers":
		key = rec["name"] + "|" + rec["provider_type"]
		label = rec["name"] + " (" + rec["provider_type"] + ")"
	case "custom_certificates":
		key = rec["name"]
		label = rec["name"]
	case "panel_settings":
		key = rec["key"]
		label = rec["key"]
		if key == "web_listeners" {
			label = "Web 监听端口"
		} else if key == alertChannelsSettingsKey {
			label = "多通道通知配置"
		} else if key == alertSettingsKey {
			label = "Webhook 通知配置"
		}
	default:
		key = fmt.Sprintf("row-%d", idx)
		label = key
	}
	return key, label
}

func formatDiffValue(v string) string {
	if len(v) > 120 {
		return v[:117] + "..."
	}
	return v
}

func computeConfigDiff(currentTables, targetTables []tableDump) ([]diffSection, diffSummary) {
	order := []string{"proxy_hosts", "layer4_rules", "managed_certificates", "ddns_records", "ip_bans", "dns_providers", "custom_certificates", "panel_settings"}
	sections := []diffSection{}
	var summary diffSummary
	for _, table := range order {
		curRows, curLabels := tableDumpToMap(currentTables, table)
		tgtRows, tgtLabels := tableDumpToMap(targetTables, table)
		sec := diffSection{
			Table:    table,
			Label:    diffTableLabels[table],
			Added:    []string{},
			Modified: []diffModifiedItem{},
			Removed:  []string{},
		}
		allKeys := make(map[string]bool, len(curRows)+len(tgtRows))
		for k := range curRows {
			allKeys[k] = true
		}
		for k := range tgtRows {
			allKeys[k] = true
		}
		keys := make([]string, 0, len(allKeys))
		for k := range allKeys {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			cur, inCur := curRows[k]
			tgt, inTgt := tgtRows[k]
			if !inCur && inTgt {
				sec.Added = append(sec.Added, tgtLabels[k])
				summary.Added++
				continue
			}
			if inCur && !inTgt {
				sec.Removed = append(sec.Removed, curLabels[k])
				summary.Removed++
				continue
			}
			fieldSet := make(map[string]bool, len(cur)+len(tgt))
			for f := range cur {
				fieldSet[f] = true
			}
			for f := range tgt {
				fieldSet[f] = true
			}
			fields := make([]string, 0, len(fieldSet))
			for f := range fieldSet {
				fields = append(fields, f)
			}
			sort.Strings(fields)
			var changes []diffFieldChange
			for _, f := range fields {
				if cur[f] != tgt[f] {
					changes = append(changes, diffFieldChange{
						Field:   f,
						Current: formatDiffValue(cur[f]),
						Target:  formatDiffValue(tgt[f]),
					})
				}
			}
			if len(changes) > 0 {
				sec.Modified = append(sec.Modified, diffModifiedItem{
					Key:     k,
					Label:   tgtLabels[k],
					Changes: changes,
				})
				summary.Modified++
			}
		}
		if len(sec.Added) > 0 || len(sec.Modified) > 0 || len(sec.Removed) > 0 {
			sections = append(sections, sec)
		}
	}
	return sections, summary
}

func (a *App) diffRecoveryBackup(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name != "previous" && name != "current" && !automaticBackupName.MatchString(name) {
		fail(w, http.StatusBadRequest, errors.New("无效的恢复点名称"))
		return
	}
	cp, err := a.readCheckpoint(name)
	if err != nil {
		fail(w, http.StatusNotFound, errors.New("没有可用的配置恢复点"))
		return
	}
	current, err := a.captureConfiguration(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法读取当前配置"))
		return
	}
	sections, summary := computeConfigDiff(current.Tables, cp.Payload.Tables)
	writeJSON(w, http.StatusOK, map[string]any{
		"checkpoint":  name,
		"created":     cp.Created,
		"has_changes": summary.Added > 0 || summary.Modified > 0 || summary.Removed > 0,
		"summary":     summary,
		"sections":    sections,
	})
}
