package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// requiredCaddyEngineTag names the decoupled Caddy engine release tag expected
// by this Viya build. It must match build/caddy/ENGINE_VERSION and can also be
// stamped via -ldflags "-X main.requiredCaddyEngineTag=...".
var requiredCaddyEngineTag = "caddy-v2.11.7-r1"

const caddyEngineVersionFile = ".caddy-engine-version"

func caddyEngineMarkerPath(caddyPath string) string {
	return filepath.Join(filepath.Dir(caddyPath), caddyEngineVersionFile)
}

func installedCaddyEngineTag(caddyPath string) string {
	raw, err := os.ReadFile(caddyEngineMarkerPath(caddyPath))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func writeCaddyEngineTag(caddyPath, tag string) error {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return nil
	}
	marker := caddyEngineMarkerPath(caddyPath)
	tmp, err := os.CreateTemp(filepath.Dir(marker), ".caddy-engine-version-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.WriteString(tmp, tag+"\n"); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), marker)
}

func caddyBinaryAvailable(caddyPath string) bool {
	if caddyPath == "" {
		return false
	}
	if strings.ContainsRune(caddyPath, filepath.Separator) || strings.ContainsRune(caddyPath, '/') {
		info, err := os.Stat(caddyPath)
		return err == nil && !info.IsDir()
	}
	_, err := exec.LookPath(caddyPath)
	return err == nil
}

// shouldDownloadCaddyEngine decides whether an upgrade or startup needs to
// fetch the standalone Caddy engine archive. Routine Viya updates share the
// same engine tag and skip downloading Caddy completely.
func shouldDownloadCaddyEngine(caddyPath, targetTag, currentBuildTag string) bool {
	if !caddyBinaryAvailable(caddyPath) {
		return true
	}
	targetTag = strings.TrimSpace(targetTag)
	if targetTag == "" {
		return false
	}
	installed := installedCaddyEngineTag(caddyPath)
	if installed != "" {
		return installed != targetTag
	}
	// Pre-split installs (<= v0.8.0) already have a working Caddy binary with no
	// marker file. Keep it during routine updates and only replace automatically
	// when a newer Viya release explicitly bumps the engine tag.
	return currentBuildTag != "" && targetTag != currentBuildTag
}

func caddyEngineAssetName() (string, error) {
	if runtime.GOOS != "linux" {
		return "", errors.New("自动下载 Caddy 引擎仅支持 Linux")
	}
	arch := runtime.GOARCH
	if arch == "arm" {
		arch = "armv7"
	}
	switch arch {
	case "amd64", "arm64", "armv7":
		return fmt.Sprintf("viya-caddy-linux-%s.tar.gz", arch), nil
	default:
		return "", fmt.Errorf("不支持的架构：%s", runtime.GOARCH)
	}
}

func extractCaddyArchiveBinary(archivePath, stageDir string) (string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", errors.New("无法打开已下载的引擎压缩包")
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", errors.New("无法解析引擎压缩包")
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return "", errors.New("无法读取引擎压缩包")
		}
		if hdr.Typeflag != tar.TypeReg || hdr.Size < 0 || hdr.Size > 256<<20 {
			continue
		}
		name := filepath.Base(hdr.Name)
		if !strings.HasPrefix(name, "caddy-linux-") {
			continue
		}
		destPath := filepath.Join(stageDir, "caddy-new")
		out, openErr := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if openErr != nil {
			return "", errors.New("无法暂存新版本引擎二进制")
		}
		_, copyErr := io.Copy(out, io.LimitReader(tr, hdr.Size))
		closeErr := out.Close()
		if copyErr != nil || closeErr != nil {
			return "", errors.New("无法读取新版本引擎二进制")
		}
		return destPath, nil
	}
	return "", errors.New("引擎压缩包缺少 Caddy 二进制文件")
}

func downloadAndInstallCaddyEngine(caddyPath, tag, tempRoot string, progress func(downloaded, total int64)) error {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		tag = requiredCaddyEngineTag
	}
	asset, err := caddyEngineAssetName()
	if err != nil {
		return err
	}
	if tempRoot == "" {
		tempRoot = os.TempDir()
	}
	if err := os.MkdirAll(tempRoot, 0700); err != nil {
		return errors.New("无法准备引擎临时目录")
	}
	if dir := filepath.Dir(caddyPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("无法创建引擎目录：%w", err)
		}
	}

	bases := releaseDownloadBases(tag)
	orderedBases, wantSum, gotValidFormat, probeErr := probeReleaseMirrors(bases, asset, 4*time.Second)
	if probeErr != nil {
		if gotValidFormat {
			return errors.New("引擎校验文件中找不到当前架构的产物")
		}
		return errors.New("无法下载引擎校验文件")
	}
	slog.Info("caddy-engine: mirror probe completed", "tag", tag, "fastest", orderedBases[0], "candidates", len(orderedBases))

	archiveFile, err := os.CreateTemp(tempRoot, "viya-caddy-*.tar.gz")
	if err != nil {
		return errors.New("无法创建引擎下载临时文件")
	}
	archivePath := archiveFile.Name()
	_ = archiveFile.Close()
	defer os.Remove(archivePath)

	var verified bool
	var checksumMismatch bool
	for i, base := range orderedBases {
		hasFallback := i < len(orderedBases)-1
		opts := downloadMonitorOptions{
			minSpeedBytesPerSec: 150 * 1024,
			warmupDuration:      5 * time.Second,
			stallTimeout:        10 * time.Second,
			hasFallback:         hasFallback,
		}
		actualSum, dlErr := downloadToFileWithProgressAndSHA256(base+"/"+asset, archivePath, 256<<20, progress, opts)
		if dlErr != nil {
			slog.Warn("caddy-engine: mirror failed or speed too low, trying next mirror", "base", base, "error", dlErr)
			_ = os.Remove(archivePath)
			continue
		}
		if actualSum != wantSum {
			slog.Warn("caddy-engine: checksum mismatch on mirror", "base", base)
			checksumMismatch = true
			_ = os.Remove(archivePath)
			continue
		}
		verified = true
		slog.Info("caddy-engine: download verified successfully", "tag", tag, "base", base)
		break
	}
	if !verified {
		if checksumMismatch {
			return errors.New("引擎下载文件校验失败，已取消安装")
		}
		return errors.New("无法下载 Caddy 引擎，请检查服务器网络")
	}

	stageDir, err := os.MkdirTemp(tempRoot, "viya-caddy-extract-*")
	if err != nil {
		return errors.New("无法创建引擎解压临时目录")
	}
	defer os.RemoveAll(stageDir)

	caddyStage, err := extractCaddyArchiveBinary(archivePath, stageDir)
	if err != nil {
		return err
	}
	_ = os.Remove(archivePath)

	if err := replaceExecutableFromFile(caddyPath, caddyStage); err != nil {
		return fmt.Errorf("无法安装 Caddy 引擎：%w", err)
	}
	if err := writeCaddyEngineTag(caddyPath, tag); err != nil {
		slog.Warn("caddy-engine: failed to write engine version marker", "path", caddyEngineMarkerPath(caddyPath), "error", err)
	}
	return nil
}
