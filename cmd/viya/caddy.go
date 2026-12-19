package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (a *App) startCaddy(dataDir string) error {
	bin := a.caddyBin
	if _, err := exec.LookPath(bin); err != nil {
		if env("VIYA_AUTO_DOWNLOAD_CADDY", "") == "1" {
			slog.Info("Caddy binary missing; downloading matching engine", "path", bin, "tag", requiredCaddyEngineTag)
			if dlErr := downloadAndInstallCaddyEngine(bin, requiredCaddyEngineTag, dataDir, nil); dlErr != nil {
				return fmt.Errorf("Caddy binary %q is unavailable and auto-download failed: %w", bin, dlErr)
			}
		} else {
			return fmt.Errorf("Caddy binary %q is unavailable (run 'viya install-caddy' or set VIYA_CADDY_BIN)", bin)
		}
	}
	initialConfig, _ := json.Marshal(map[string]any{"admin": map[string]any{"listen": a.adminListen, "config": map[string]any{"persist": false}}, "apps": map[string]any{}})
	initial := initialConfig
	configPath := filepath.Join(dataDir, "bootstrap-caddy.json")
	if err := os.WriteFile(configPath, initial, 0600); err != nil {
		return err
	}
	ready := make(chan error, 1)
	go a.superviseCaddy(configPath, ready)
	select {
	case err := <-ready:
		return err
	case <-time.After(35 * time.Second):
		return errors.New("等待 Caddy 启动和配置加载超时")
	case <-a.ctx.Done():
		return errors.New("启动被中断")
	}
}

func (a *App) superviseCaddy(configPath string, firstReady chan<- error) {
	first := true
	backoff := time.Second
	for a.ctx.Err() == nil {
		cmd := exec.Command(a.caddyBin, "run", "--config", configPath)
		stdoutLog := &caddyLogWriter{app: a, stream: "stdout"}
		stderrLog := &caddyLogWriter{app: a, stream: "stderr"}
		cmd.Stdout, cmd.Stderr = stdoutLog, stderrLog
		if err := cmd.Start(); err != nil {
			if first {
				firstReady <- err
				first = false
			}
			slog.Error("start Caddy", "error", err, "retry_in", backoff)
			if !waitContext(a.ctx, backoff) {
				return
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		a.caddyAdminUp.Store(false)
		a.setCaddyReady(false)
		a.caddyPID.Store(int64(cmd.Process.Pid))
		slog.Info("Caddy process started", "pid", cmd.Process.Pid)
		done := make(chan struct{})
		var processErr error
		go func() {
			processErr = cmd.Wait()
			a.caddyPID.CompareAndSwap(int64(cmd.Process.Pid), 0)
			stdoutLog.Flush()
			stderrLog.Flush()
			close(done)
		}()
		readyErr := waitAdmin(a.ctx, done, &processErr, a.adminURL, 10*time.Second)
		if readyErr == nil {
			// Keep the process and panel available for a manual retry if the
			// saved configuration fails. A responsive bootstrap is not ready.
			loadErr := a.reconcileCaddy()
			if loadErr != nil {
				slog.Error("saved proxy rules could not be applied; inspect the program logs")
			} else {
				slog.Info("saved proxy rules reconciled")
			}
			if first {
				firstReady <- loadErr
				first = false
			}
			backoff = time.Second
		} else {
			if first {
				firstReady <- readyErr
				first = false
			}
			_ = cmd.Process.Kill()
		}
		select {
		case <-done:
			a.caddyAdminUp.Store(false)
			a.setCaddyReady(false)
			if a.ctx.Err() != nil {
				return
			}
			slog.Error("Caddy exited; restarting", "error", processErr, "retry_in", backoff)
			a.notify("caddy_exited", "Caddy 进程退出",
				fmt.Sprintf("代理引擎已退出，将在 %.0f 秒后重启。错误：%v", backoff.Seconds(), processErr))
		case <-a.ctx.Done():
			_ = cmd.Process.Signal(os.Interrupt)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
			return
		}
		if !waitContext(a.ctx, backoff) {
			return
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (a *App) reconcileCaddy() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.setCaddyReady(false)
	a.caddyAdminUp.Store(true)
	return a.applyLocked(a.ctx)
}

func probeCaddyAdmin(ctx context.Context, client *http.Client, adminURL string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(adminURL, "/")+"/config/", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return false
	}
	// The bootstrap contains the admin listener and an empty apps object.
	// Reject HTML, null, arrays, and unrelated JSON success responses.
	var config struct {
		Admin struct {
			Listen string `json:"listen"`
		} `json:"admin"`
		Apps map[string]json.RawMessage `json:"apps"`
	}
	const limit = 20 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	return err == nil && len(body) <= limit && json.Unmarshal(body, &config) == nil &&
		(config.Admin.Listen != "" || config.Apps != nil)
}

func waitAdmin(ctx context.Context, done <-chan struct{}, processErr *error, adminURL string, timeout time.Duration) error {
	client := http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		ready := probeCaddyAdmin(probeCtx, &client, adminURL)
		select {
		case <-done:
			return fmt.Errorf("Caddy exited before Admin API became ready: %w", *processErr)
		default:
		}
		if ready {
			return nil
		}
		select {
		case <-done:
			return fmt.Errorf("Caddy exited before Admin API became ready: %w", *processErr)
		case <-ticker.C:
		case <-probeCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("等待 Caddy Admin API 超时")
		}
	}
}

func waitContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (a *App) setCaddyReady(ready bool) {
	// Loading a configuration confirms both states. A rejected configuration
	// alone does not mean the admin endpoint is down.
	if ready {
		a.caddyAdminUp.Store(true)
	}
	a.caddyReady.Store(ready)
}

func (a *App) isCaddyReady() bool {
	return a.caddyReady.Load()
}

func caddyAdminListen(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("Caddy Admin API 必须是带主机和端口的本地 HTTP 地址")
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil || port == "" {
		return "", errors.New("Caddy Admin API 必须包含端口")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return "", errors.New("Caddy Admin API 端口无效")
	}
	ip := net.ParseIP(host)
	if !(ip != nil && ip.IsLoopback() || strings.EqualFold(host, "localhost")) {
		return "", errors.New("Caddy Admin API 必须使用回环地址")
	}
	return net.JoinHostPort(host, port), nil
}
