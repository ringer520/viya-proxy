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
	"runtime"
	"strconv"
	"strings"
	"time"
)

// caddyReconcileError distinguishes a Caddy binary that started cleanly with a
// live Admin API from a binary that crashed or never became ready. During a
// fresh install or a pre-existing port conflict, keeping the working engine and
// surfacing a warning is better than deleting or rolling it back.
type caddyReconcileError struct {
	err error
}

func (e *caddyReconcileError) Error() string {
	return e.err.Error()
}

func (e *caddyReconcileError) Unwrap() error {
	return e.err
}

func (a *App) getCaddyBin() string {
	a.caddyMu.Lock()
	defer a.caddyMu.Unlock()
	return a.caddyBin
}

func (a *App) getCaddyBaseBin() string {
	a.caddyMu.Lock()
	defer a.caddyMu.Unlock()
	if a.caddyBaseBin != "" {
		return a.caddyBaseBin
	}
	return a.caddyBin
}

func (a *App) setCaddyBin(path, tag string) {
	a.caddyMu.Lock()
	a.caddyBin = path
	a.caddyEngineTagStr = strings.TrimSpace(tag)
	a.caddyMu.Unlock()
}

func (a *App) getCaddyEngineTag() string {
	a.caddyMu.Lock()
	defer a.caddyMu.Unlock()
	return a.caddyEngineTagStr
}

func (a *App) getCaddyVersion() string {
	a.caddyMu.Lock()
	defer a.caddyMu.Unlock()
	return a.caddyVersionStr
}

func (a *App) caddyInstalled() bool {
	return caddyBinaryAvailable(a.getCaddyBin())
}

func (a *App) refreshCaddyMetadata() {
	bin := a.getCaddyBin()
	tag := installedCaddyEngineTag(bin)
	var ver string
	if caddyBinaryAvailable(bin) {
		baseCtx := a.ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		ctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
		out, err := exec.CommandContext(ctx, bin, "version").Output()
		cancel()
		if err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				line = strings.TrimSpace(line)
				if line != "" {
					if fields := strings.Fields(line); len(fields) > 0 {
						ver = fields[0]
					}
					break
				}
			}
		}
	}
	a.caddyMu.Lock()
	a.caddyEngineTagStr = tag
	a.caddyVersionStr = ver
	a.caddyMu.Unlock()
}

func stopCaddyProcess(proc *os.Process, done <-chan struct{}) {
	if proc == nil {
		return
	}
	if runtime.GOOS == "windows" {
		_ = proc.Kill()
		<-done
		return
	}
	_ = proc.Signal(os.Interrupt)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = proc.Kill()
		<-done
	}
}

func waitCaddyBackoff(ctx context.Context, d time.Duration, reloadCh <-chan chan error, stopCh <-chan chan struct{}) (chan error, chan struct{}) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil, nil
	case reply := <-reloadCh:
		return reply, nil
	case doneCh := <-stopCh:
		return nil, doneCh
	case <-ctx.Done():
		return nil, nil
	}
}

func (a *App) ensureCaddyBootstrap(dataDir string) (string, error) {
	initialConfig, _ := json.Marshal(map[string]any{"admin": map[string]any{"listen": a.adminListen, "config": map[string]any{"persist": false}}, "apps": map[string]any{}})
	configPath := filepath.Join(dataDir, "bootstrap-caddy.json")
	if err := os.WriteFile(configPath, initialConfig, 0600); err != nil {
		return "", err
	}
	return configPath, nil
}

func (a *App) restartOrStartCaddy(ctx context.Context) error {
	a.caddyMu.Lock()
	supervising := a.caddySupervising
	reloadCh := a.caddyReloadCh
	dataDir := a.dataDir
	a.caddyMu.Unlock()
	if !supervising || reloadCh == nil {
		return a.startCaddy(dataDir)
	}
	reply := make(chan error, 1)
	waitTimer := time.NewTimer(40 * time.Second)
	defer waitTimer.Stop()
	select {
	case reloadCh <- reply:
	case <-ctx.Done():
		return ctx.Err()
	case <-a.ctx.Done():
		return errors.New("服务正在退出")
	case <-waitTimer.C:
		return errors.New("等待 Caddy 重启超时")
	}
	select {
	case err := <-reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-a.ctx.Done():
		return errors.New("服务正在退出")
	case <-waitTimer.C:
		return errors.New("等待 Caddy 启动和配置加载超时")
	}
}

func (a *App) stopCaddySupervisor(ctx context.Context) error {
	a.caddyMu.Lock()
	supervising := a.caddySupervising
	stopCh := a.caddyStopCh
	a.caddyMu.Unlock()
	if !supervising || stopCh == nil {
		return nil
	}
	done := make(chan struct{})
	waitTimer := time.NewTimer(15 * time.Second)
	defer waitTimer.Stop()
	select {
	case stopCh <- done:
	case <-ctx.Done():
		return ctx.Err()
	case <-a.ctx.Done():
		return nil
	case <-waitTimer.C:
		return errors.New("等待 Caddy 停止超时")
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-a.ctx.Done():
		return nil
	case <-waitTimer.C:
		return errors.New("等待 Caddy 停止超时")
	}
}

func (a *App) startCaddy(dataDir string) error {
	bin := a.getCaddyBin()
	if _, err := exec.LookPath(bin); err != nil {
		if env("VIYA_AUTO_DOWNLOAD_CADDY", "") == "1" {
			slog.Info("Caddy binary missing; downloading matching engine", "path", bin, "tag", requiredCaddyEngineTag)
			if dlErr := downloadAndInstallCaddyEngine(bin, requiredCaddyEngineTag, dataDir, nil); dlErr != nil {
				return fmt.Errorf("Caddy binary %q is unavailable and auto-download failed: %w", bin, dlErr)
			}
			a.refreshCaddyMetadata()
		} else {
			return fmt.Errorf("Caddy binary %q is unavailable (run 'viya install-caddy' or set VIYA_CADDY_BIN)", bin)
		}
	}
	configPath, err := a.ensureCaddyBootstrap(dataDir)
	if err != nil {
		return err
	}
	a.caddyMu.Lock()
	a.caddyConfigPath = configPath
	a.caddySupervising = true
	if a.caddyReloadCh == nil {
		a.caddyReloadCh = make(chan chan error, 1)
	}
	if a.caddyStopCh == nil {
		a.caddyStopCh = make(chan chan struct{}, 1)
	}
	a.caddyMu.Unlock()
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
	var pendingReply chan error
	deliver := func(err error) {
		if first {
			firstReady <- err
			first = false
		}
		if pendingReply != nil {
			pendingReply <- err
			pendingReply = nil
		}
	}
	a.caddyMu.Lock()
	reloadCh := a.caddyReloadCh
	stopCh := a.caddyStopCh
	a.caddyMu.Unlock()
	for a.ctx.Err() == nil {
		bin := a.getCaddyBin()
		if !caddyBinaryAvailable(bin) {
			a.caddyReloading.Store(false)
			deliver(fmt.Errorf("Caddy binary %q is unavailable", bin))
			a.caddyMu.Lock()
			a.caddySupervising = false
			a.caddyMu.Unlock()
			a.caddyAdminUp.Store(false)
			a.setCaddyReady(false)
			slog.Info("Caddy supervisor stopped: binary unavailable", "bin", bin)
			return
		}
		cmd := exec.Command(bin, "run", "--config", configPath)
		stdoutLog := &caddyLogWriter{app: a, stream: "stdout"}
		stderrLog := &caddyLogWriter{app: a, stream: "stderr"}
		cmd.Stdout, cmd.Stderr = stdoutLog, stderrLog
		if err := cmd.Start(); err != nil {
			a.caddyReloading.Store(false)
			deliver(err)
			slog.Error("start Caddy", "error", err, "retry_in", backoff)
			reply, doneCh := waitCaddyBackoff(a.ctx, backoff, reloadCh, stopCh)
			if doneCh != nil {
				a.caddyMu.Lock()
				a.caddySupervising = false
				a.caddyMu.Unlock()
				a.caddyAdminUp.Store(false)
				a.setCaddyReady(false)
				close(doneCh)
				return
			}
			if reply != nil {
				pendingReply = reply
				a.caddyReloading.Store(true)
				backoff = time.Second
				continue
			}
			if a.ctx.Err() != nil {
				return
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		a.caddyAdminUp.Store(false)
		a.setCaddyReady(false)
		a.caddyPID.Store(int64(cmd.Process.Pid))
		slog.Info("Caddy process started", "pid", cmd.Process.Pid, "bin", bin)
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
			// Always clear caddyReloading before reconcileCaddy() acquires a.mu
			// so applyLocked() waiting on caddyReloading can never deadlock.
			a.caddyReloading.Store(false)
			// Keep the process and panel available for a manual retry if the
			// saved configuration fails. A responsive bootstrap is not ready.
			loadErr := a.reconcileCaddy()
			if loadErr != nil {
				slog.Error("saved proxy rules could not be applied; inspect the program logs")
			} else {
				slog.Info("saved proxy rules reconciled")
			}
			deliver(loadErr)
			backoff = time.Second
		} else {
			a.caddyReloading.Store(false)
			stopCaddyProcess(cmd.Process, done)
			a.caddyAdminUp.Store(false)
			a.setCaddyReady(false)
			hadReload := pendingReply != nil
			deliver(readyErr)
			if a.ctx.Err() != nil {
				return
			}
			if !hadReload {
				slog.Error("Caddy exited; restarting", "error", processErr, "retry_in", backoff)
				a.notify("caddy_exited", "Caddy 进程退出",
					fmt.Sprintf("代理引擎已退出，将在 %.0f 秒后重启。错误：%v", backoff.Seconds(), processErr))
			}
			reply, doneCh := waitCaddyBackoff(a.ctx, backoff, reloadCh, stopCh)
			if doneCh != nil {
				a.caddyMu.Lock()
				a.caddySupervising = false
				a.caddyMu.Unlock()
				a.caddyAdminUp.Store(false)
				a.setCaddyReady(false)
				close(doneCh)
				return
			}
			if reply != nil {
				pendingReply = reply
				a.caddyReloading.Store(true)
				backoff = time.Second
				continue
			}
			if a.ctx.Err() != nil {
				return
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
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
		case reply := <-reloadCh:
			slog.Info("Caddy reload requested for engine swap")
			a.caddyReloading.Store(true)
			a.caddyAdminUp.Store(false)
			a.setCaddyReady(false)
			stopCaddyProcess(cmd.Process, done)
			pendingReply = reply
			backoff = time.Second
			continue
		case doneCh := <-stopCh:
			slog.Info("Caddy stop requested for rollback")
			a.caddyReloading.Store(true)
			a.caddyAdminUp.Store(false)
			a.setCaddyReady(false)
			stopCaddyProcess(cmd.Process, done)
			a.caddyReloading.Store(false)
			a.caddyMu.Lock()
			a.caddySupervising = false
			a.caddyMu.Unlock()
			close(doneCh)
			return
		case <-a.ctx.Done():
			stopCaddyProcess(cmd.Process, done)
			return
		}
		reply, doneCh := waitCaddyBackoff(a.ctx, backoff, reloadCh, stopCh)
		if doneCh != nil {
			a.caddyMu.Lock()
			a.caddySupervising = false
			a.caddyMu.Unlock()
			a.caddyAdminUp.Store(false)
			a.setCaddyReady(false)
			close(doneCh)
			return
		}
		if reply != nil {
			pendingReply = reply
			a.caddyReloading.Store(true)
			backoff = time.Second
			continue
		}
		if a.ctx.Err() != nil {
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
	if err := a.applyLocked(a.ctx); err != nil {
		return &caddyReconcileError{err: err}
	}
	return nil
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
