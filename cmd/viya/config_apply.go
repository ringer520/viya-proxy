package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

func (a *App) applyLocked(ctx context.Context) (result error) {
	// Once a mutation is saved, finish or recover independently of the browser.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	// Wait briefly when an engine hot-swap is restarting the Caddy process so
	// concurrent saves or auto-ban applies do not fail against a closed Admin API.
	// superviseCaddy clears caddyReloading before calling reconcileCaddy(), so
	// this wait cannot deadlock with a.mu.
	if a.caddyReloading.Load() {
		waitDeadline := time.Now().Add(15 * time.Second)
		for a.caddyReloading.Load() && time.Now().Before(waitDeadline) {
			if !waitContext(ctx, 50*time.Millisecond) {
				return ctx.Err()
			}
		}
	}
	a.setApplyStage("compiling", "正在生成配置")
	var body []byte
	defer func() {
		if result != nil {
			a.setApplyStage("failed", "存在未生效的配置，请重试应用或使用恢复点恢复")
			if len(body) > 0 {
				a.journalApplication(body, false)
			}
		}
	}()
	compiled, err := a.compileConfig(ctx)
	if err != nil {
		return err
	}
	body = compiled
	a.journalApplication(body, false)
	if !a.caddyAdminUp.Load() {
		// Run the standalone validator only when live Caddy /load is not available;
		// live /load validates atomically in-process and rolls back on error.
		a.setApplyStage("validating", "正在校验 Caddy 配置")
		configFile, err := os.CreateTemp("", "viya-caddy-*.json")
		if err != nil {
			return err
		}
		defer os.Remove(configFile.Name())
		if err := configFile.Chmod(0600); err != nil {
			configFile.Close()
			return err
		}
		if _, err := configFile.Write(body); err != nil {
			configFile.Close()
			return err
		}
		if err := configFile.Close(); err != nil {
			return err
		}
		validate := exec.CommandContext(ctx, a.getCaddyBin(), "validate", "--config", configFile.Name())
		if output, err := validate.CombinedOutput(); err != nil {
			return fmt.Errorf("caddy validate: %s: %w", strings.TrimSpace(string(output)), err)
		}
	}
	a.setApplyStage("applying", "正在平滑加载配置")
	previous, err := a.livePolicyConfig(ctx)
	if err != nil {
		a.caddyAdminUp.Store(false)
		a.setCaddyReady(false)
		return fmt.Errorf("cannot snapshot running Caddy configuration; apply cancelled: %w", err)
	}
	a.caddyAdminUp.Store(true)
	pid := a.caddyPID.Load()
	loaded := false
	defer func() {
		if result != nil && !loaded {
			recoveryCtx, recoveryCancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer recoveryCancel()
			if err := a.restoreLivePolicyConfig(recoveryCtx, previous); err != nil {
				a.setCaddyReady(false)
				result = fmt.Errorf("application failed and runtime recovery could not be confirmed: %w", err)
			} else if pid == 0 || a.caddyPID.Load() == pid {
				a.caddyAdminUp.Store(true)
			}
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(a.adminURL, "/")+"/load", strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		a.caddyAdminUp.Store(false)
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		// Drain bounded error output for connection reuse, without exposing secrets.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		cause := fmt.Errorf("Caddy returned %s", resp.Status)
		return cause
	}
	loaded = true
	if pid == 0 || a.caddyPID.Load() == pid {
		a.setCaddyReady(true)
	}
	a.journalApplication(body, true)
	if err := a.cleanupDeletedSites(ctx); err != nil {
		slog.Warn("deferred static file cleanup failed; will retry after next apply", "error", err)
	}
	if err := a.saveCheckpoint(ctx, body); err != nil {
		a.setApplyStage("applied-warning", "配置已生效，但恢复点保存失败")
		a.journalApplication(body, true)
		return nil
	}
	a.setApplyStage("applied", "配置已生效")
	a.journalApplication(body, true)
	return nil
}
