package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var (
	// verifyUploadedBinaryFn allows cross-platform unit tests on non-Linux hosts.
	verifyUploadedBinaryFn = verifyLinuxELFArch
)

func verifyLinuxELFArch(path string) error {
	f, err := elf.Open(path)
	if err != nil {
		return errors.New("上传的文件不是有效的 Linux 可执行程序")
	}
	defer f.Close()
	var want elf.Machine
	switch runtime.GOARCH {
	case "amd64":
		want = elf.EM_X86_64
	case "arm64":
		want = elf.EM_AARCH64
	case "arm":
		want = elf.EM_ARM
	default:
		return fmt.Errorf("unsupported architecture %s", runtime.GOARCH)
	}
	if f.Machine != want {
		return errors.New("上传文件的 CPU 架构与当前服务器不匹配")
	}
	return nil
}

func validateOptionalSHA256(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", nil
	}
	if len(s) != 64 {
		return "", errors.New("SHA-256 校验值必须是 64 位十六进制字符串")
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", errors.New("SHA-256 校验值必须是 64 位十六进制字符串")
	}
	return s, nil
}

func saveUploadedMultipartFile(src io.Reader, destPath string, maxBytes int64) (actualSHA string, isGzip bool, err error) {
	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return "", false, errors.New("无法创建上传临时文件")
	}
	hasher := sha256.New()
	limited := io.LimitReader(src, maxBytes+1)
	buf := make([]byte, 64*1024)
	var total int64
	var head [2]byte
	var headLen int
	for {
		n, readErr := limited.Read(buf)
		if n > 0 {
			if headLen < 2 {
				copied := copy(head[headLen:], buf[:n])
				headLen += copied
			}
			total += int64(n)
			if total > maxBytes {
				out.Close()
				_ = os.Remove(destPath)
				return "", false, errors.New("上传文件超过大小限制")
			}
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				out.Close()
				_ = os.Remove(destPath)
				return "", false, errors.New("写入上传临时文件失败")
			}
			_, _ = hasher.Write(buf[:n])
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			out.Close()
			_ = os.Remove(destPath)
			return "", false, errors.New("读取上传文件失败")
		}
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(destPath)
		return "", false, errors.New("保存上传临时文件失败")
	}
	if total == 0 {
		_ = os.Remove(destPath)
		return "", false, errors.New("上传文件为空")
	}
	return hex.EncodeToString(hasher.Sum(nil)), headLen == 2 && head[0] == 0x1f && head[1] == 0x8b, nil
}

func extractCaddyArchiveWithTag(archivePath, stageDir string) (binaryPath, tag string, err error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", "", errors.New("无法打开已上传的压缩包")
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", "", errors.New("无法解析压缩包")
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return "", "", errors.New("无法读取压缩包内容")
		}
		if hdr.Typeflag != tar.TypeReg || hdr.Size < 0 || hdr.Size > 256<<20 {
			continue
		}
		if strings.Contains(hdr.Name, "..") || strings.HasPrefix(hdr.Name, "/") {
			return "", "", errors.New("压缩包包含非法路径")
		}
		base := filepath.Base(hdr.Name)
		if base == "ENGINE_VERSION" && hdr.Size <= 128 {
			raw, rErr := io.ReadAll(io.LimitReader(tr, hdr.Size))
			if rErr == nil {
				tag = strings.TrimSpace(string(raw))
			}
			continue
		}
		if base == "caddy" || strings.HasPrefix(base, "caddy-linux-") {
			dest := filepath.Join(stageDir, "caddy-new")
			out, oErr := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
			if oErr != nil {
				return "", "", errors.New("无法暂存 Caddy 核心文件")
			}
			_, cErr := io.Copy(out, io.LimitReader(tr, hdr.Size))
			closeErr := out.Close()
			if cErr != nil || closeErr != nil {
				return "", "", errors.New("无法解压 Caddy 核心文件")
			}
			binaryPath = dest
		}
	}
	if binaryPath == "" {
		return "", "", errors.New("压缩包中未找到 Caddy 核心二进制文件")
	}
	return binaryPath, tag, nil
}

func (a *App) uploadVersionUpdateHandler(w http.ResponseWriter, r *http.Request) {
	if !updateRunMu.TryLock() {
		fail(w, http.StatusConflict, errors.New("已有更新任务正在进行，请等待完成"))
		return
	}
	defer updateRunMu.Unlock()
	if !canSelfUpdate() {
		fail(w, http.StatusBadRequest, errors.New("当前运行环境不支持自动更新（容器或非 Linux），请拉取新镜像或手动替换二进制"))
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Minute))
	r.Body = http.MaxBytesReader(w, r.Body, 80<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		fail(w, http.StatusBadRequest, errors.New("请使用 multipart/form-data 上传离线包"))
		return
	}
	tempRoot := a.dataDir
	if tempRoot == "" {
		tempRoot = os.TempDir()
	}
	archiveFile, err := os.CreateTemp(tempRoot, "viya-offline-*.tar.gz")
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法创建上传临时文件"))
		return
	}
	archivePath := archiveFile.Name()
	_ = archiveFile.Close()
	defer os.Remove(archivePath)

	var wantSHA, actualSHA string
	var gotFile, isGzip bool
	for {
		part, pErr := mr.NextPart()
		if errors.Is(pErr, io.EOF) {
			break
		}
		if pErr != nil {
			fail(w, http.StatusBadRequest, errors.New("上传内容解析失败"))
			return
		}
		switch part.FormName() {
		case "sha256":
			raw, _ := io.ReadAll(io.LimitReader(part, 256))
			wantSHA, err = validateOptionalSHA256(string(raw))
			_ = part.Close()
			if err != nil {
				fail(w, http.StatusBadRequest, err)
				return
			}
		case "file":
			actualSHA, isGzip, err = saveUploadedMultipartFile(part, archivePath, 75<<20)
			_ = part.Close()
			if err != nil {
				fail(w, http.StatusBadRequest, err)
				return
			}
			gotFile = true
		default:
			_ = part.Close()
		}
	}
	if !gotFile {
		fail(w, http.StatusBadRequest, errors.New("请选择要上传的离线更新包"))
		return
	}
	if !isGzip {
		fail(w, http.StatusBadRequest, errors.New("离线更新包必须是 .tar.gz 压缩包"))
		return
	}
	if wantSHA != "" && actualSHA != wantSHA {
		fail(w, http.StatusBadRequest, errors.New("文件 SHA-256 校验不匹配"))
		return
	}

	setVersionUpdateWarning("")
	setVersionUpdateProgress("校验离线更新包", 40, nil)
	stageDir, err := os.MkdirTemp(tempRoot, "viya-offline-extract-*")
	if err != nil {
		setVersionUpdateProgress("更新失败", 0, errors.New("无法创建解压临时目录"))
		fail(w, http.StatusInternalServerError, errors.New("无法创建解压临时目录"))
		return
	}
	defer os.RemoveAll(stageDir)

	viyaStage, caddyStage, caddyEngineTag, err := extractArchiveBinaries(archivePath, stageDir)
	if err != nil {
		setVersionUpdateProgress("更新失败", 0, err)
		fail(w, http.StatusBadRequest, err)
		return
	}
	if err := verifyUploadedBinaryFn(viyaStage); err != nil {
		setVersionUpdateProgress("更新失败", 0, err)
		fail(w, http.StatusBadRequest, err)
		return
	}
	if err := os.Chmod(viyaStage, 0755); err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法设置新版本执行权限"))
		return
	}
	vCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	out, vErr := exec.CommandContext(vCtx, viyaStage, "version").CombinedOutput()
	cancel()
	if vErr != nil || !strings.Contains(string(out), "Viya ") {
		err = errors.New("新版本 Viya 二进制自检失败，已取消替换")
		setVersionUpdateProgress("更新失败", 0, err)
		fail(w, http.StatusBadRequest, err)
		return
	}
	detectedVersion := ""
	if fields := strings.Fields(strings.Split(string(out), "\n")[0]); len(fields) >= 2 {
		detectedVersion = fields[1]
	}

	setVersionUpdateProgress("替换程序文件", 90, nil)
	selfPath, err := os.Executable()
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法定位当前程序路径"))
		return
	}
	if err := replaceExecutableFromFile(selfPath, viyaStage); err != nil {
		err = errors.New("无法替换主程序文件")
		setVersionUpdateProgress("更新失败", 0, err)
		fail(w, http.StatusInternalServerError, err)
		return
	}
	caddyPath := a.getCaddyBin()
	if caddyPath == "" {
		caddyPath = filepath.Join(filepath.Dir(selfPath), "caddy")
	}
	if caddyStage != "" {
		installed := installedCaddyEngineTag(caddyPath)
		if caddyEngineTag != "" && installed != "" && compareCaddyEngineTag(installed, caddyEngineTag) > 0 {
			slog.Info("offline-update: skipping bundled Caddy to avoid downgrading newer local engine", "installed", installed, "bundled", caddyEngineTag)
		} else if warning := swapEngineBinaryWith(caddyPath, func() error {
			if err := replaceExecutableFromFile(caddyPath, caddyStage); err != nil {
				return err
			}
			_ = writeCaddyEngineTag(caddyPath, caddyEngineTag)
			return nil
		}); warning != "" {
			setVersionUpdateWarning(warning)
		}
	}
	warning := currentUpdateWarning()
	if !supervisedRestart() {
		setVersionUpdateProgress("等待手动重启", 100, nil)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarting": false, "restart_required": true, "version": detectedVersion, "warning": warning, "sha256": actualSHA})
		return
	}
	setVersionUpdateProgress("正在重启", 99, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarting": true, "version": detectedVersion, "warning": warning, "sha256": actualSHA})
	_ = requestProcessRestartWith(true, "offline-update")
}

func (a *App) uploadCaddyEngineHandler(w http.ResponseWriter, r *http.Request) {
	if !updateRunMu.TryLock() {
		fail(w, http.StatusConflict, errors.New("已有更新任务正在进行，请等待完成"))
		return
	}
	defer updateRunMu.Unlock()
	if !caddyEngineCanManageFn() {
		fail(w, http.StatusBadRequest, errors.New("当前运行环境不支持在网页中管理 Caddy 核心（仅支持 Linux）"))
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Minute))
	r.Body = http.MaxBytesReader(w, r.Body, 128<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		fail(w, http.StatusBadRequest, errors.New("请使用 multipart/form-data 上传离线核心包"))
		return
	}
	tempRoot := a.dataDir
	if tempRoot == "" {
		tempRoot = os.TempDir()
	}
	uploadFile, err := os.CreateTemp(tempRoot, "viya-caddy-upload-*")
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("无法创建上传临时文件"))
		return
	}
	uploadPath := uploadFile.Name()
	_ = uploadFile.Close()
	defer os.Remove(uploadPath)

	var wantSHA, actualSHA, explicitTag string
	var gotFile, isGzip bool
	for {
		part, pErr := mr.NextPart()
		if errors.Is(pErr, io.EOF) {
			break
		}
		if pErr != nil {
			fail(w, http.StatusBadRequest, errors.New("上传内容解析失败"))
			return
		}
		switch part.FormName() {
		case "sha256":
			raw, _ := io.ReadAll(io.LimitReader(part, 256))
			wantSHA, err = validateOptionalSHA256(string(raw))
			_ = part.Close()
			if err != nil {
				fail(w, http.StatusBadRequest, err)
				return
			}
		case "tag":
			raw, _ := io.ReadAll(io.LimitReader(part, 128))
			explicitTag = strings.TrimSpace(string(raw))
			_ = part.Close()
			if len(explicitTag) > 64 || strings.ContainsAny(explicitTag, "\r\n\x00/\\") {
				fail(w, http.StatusBadRequest, errors.New("引擎版本标签格式无效"))
				return
			}
		case "file":
			actualSHA, isGzip, err = saveUploadedMultipartFile(part, uploadPath, 120<<20)
			_ = part.Close()
			if err != nil {
				fail(w, http.StatusBadRequest, err)
				return
			}
			gotFile = true
		default:
			_ = part.Close()
		}
	}
	if !gotFile {
		fail(w, http.StatusBadRequest, errors.New("请选择要上传的 Caddy 核心包或二进制文件"))
		return
	}
	if wantSHA != "" && actualSHA != wantSHA {
		fail(w, http.StatusBadRequest, errors.New("文件 SHA-256 校验不匹配"))
		return
	}

	runID := startCaddyEngineProgressRun()
	setCaddyEngineProgressRun(runID, "校验离线核心包", 45, "", nil)
	stageDir, err := os.MkdirTemp(tempRoot, "viya-caddy-offline-*")
	if err != nil {
		setCaddyEngineProgressRun(runID, "引擎更新失败", 0, "", errors.New("无法创建引擎解压临时目录"))
		fail(w, http.StatusInternalServerError, errors.New("无法创建引擎解压临时目录"))
		return
	}
	defer os.RemoveAll(stageDir)

	stagedPath := uploadPath
	archiveTag := ""
	if isGzip {
		stagedPath, archiveTag, err = extractCaddyArchiveWithTag(uploadPath, stageDir)
		if err != nil {
			setCaddyEngineProgressRun(runID, "引擎更新失败", 0, "", err)
			fail(w, http.StatusBadRequest, err)
			return
		}
	}
	if err := verifyUploadedBinaryFn(stagedPath); err != nil {
		setCaddyEngineProgressRun(runID, "引擎更新失败", 0, "", err)
		fail(w, http.StatusBadRequest, err)
		return
	}
	targetTag := explicitTag
	if targetTag == "" {
		targetTag = archiveTag
	}
	if targetTag == "" {
		targetTag = "offline-custom"
	}

	targetPath, storageMode := caddyInstallTarget(a.getCaddyBaseBin(), a.dataDir)
	warning, err := a.swapAndRestartCaddyEngine(targetPath, stagedPath, targetTag)
	if err != nil {
		setCaddyEngineProgressRun(runID, "引擎更新失败", 0, "", err)
		fail(w, http.StatusBadGateway, err)
		return
	}
	setCaddyEngineProgressRun(runID, "代理引擎已就绪", 100, warning, nil)
	payload := map[string]any{
		"ok":              true,
		"installed":       true,
		"current_tag":     a.getCaddyEngineTag(),
		"current_version": a.getCaddyVersion(),
		"storage_mode":    storageMode,
		"target_tag":      targetTag,
		"sha256":          actualSHA,
	}
	if warning != "" {
		payload["warning"] = warning
	}
	writeJSON(w, http.StatusOK, payload)
}
