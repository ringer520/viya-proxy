package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// requiredCaddyEngineTag names the decoupled Caddy engine release tag expected
// by this Viya build. It must match build/caddy/ENGINE_VERSION and can also be
// stamped via -ldflags "-X main.requiredCaddyEngineTag=...".
var requiredCaddyEngineTag = "caddy-v2.11.7-r1"

const (
	caddyEngineVersionFile = ".caddy-engine-version"
	caddyEngineCacheTTL    = 15 * time.Minute
)

var caddyEngineTagHTMLRE = regexp.MustCompile(`/` + updateRepoOwner + `/` + updateRepoName + `/releases/tag/(caddy-v[0-9A-Za-z._-]+)`)

type caddyUpdateProgress struct {
	RunID   int64  `json:"run_id"`
	Active  bool   `json:"active"`
	Done    bool   `json:"done"`
	Success bool   `json:"success"`
	Stage   string `json:"stage"`
	Percent int    `json:"percent"`
	Warning string `json:"warning,omitempty"`
	Error   string `json:"error,omitempty"`
}

type caddyEngineStatus struct {
	Installed       bool   `json:"installed"`
	Running         bool   `json:"running"`
	AdminReady      bool   `json:"admin_ready"`
	Ready           bool   `json:"ready"`
	CurrentVersion  string `json:"current_version,omitempty"`
	CurrentTag      string `json:"current_tag,omitempty"`
	RequiredTag     string `json:"required_tag"`
	LatestTag       string `json:"latest_tag,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	ReleaseURL      string `json:"release_url,omitempty"`
	Notes           string `json:"notes,omitempty"`
	InDocker        bool   `json:"in_docker"`
	CanManage       bool   `json:"can_manage"`
	StorageMode     string `json:"storage_mode"`
	ActiveSource    string `json:"active_source"`
	CheckedAt       string `json:"checked_at,omitempty"`
	Error           string `json:"error,omitempty"`
}

const caddyReconcileWarning = "Caddy 核心已就绪，但当前代理配置未成功应用，请检查端口占用或程序日志。"

var (
	caddyEngineCacheMu      sync.Mutex
	caddyEngineCacheRelease *releaseInfo
	caddyEngineCacheAt      time.Time
	caddyEngineInFlight     *releaseFlight
	caddyEngineProgressMu   sync.RWMutex
	caddyEngineProgress     = caddyUpdateProgress{Stage: "idle", Percent: 0}
	caddyUpdateRunSeq       atomic.Int64

	// Test hooks default to real production helpers.
	caddyEngineReleaseBasesFn   = releaseDownloadBases
	caddyEngineFetchLatestFn    = fetchLatestCaddyEngineRelease
	caddyEngineAssetNameFn      = caddyEngineAssetName
	caddyEngineCanManageFn      = canManageCaddyEngine
	caddyEngineAPIURL           = fmt.Sprintf("https://api.github.com/repos/%s/%s/releases?per_page=30", updateRepoOwner, updateRepoName)
	caddyEnginePageCandidatesFn = caddyEngineReleasesPageCandidates
)

// cleanupStaleEngineTempFiles removes leftover temporary archives, extraction
// directories, and atomic-rename staging files from interrupted updates while
// never touching active binaries, marker files, or databases.
func cleanupStaleEngineTempFiles(dataDir, binDir string) {
	if dataDir != "" {
		if entries, err := os.ReadDir(dataDir); err == nil {
			for _, e := range entries {
				name := e.Name()
				if (strings.HasPrefix(name, "viya-caddy-") && strings.HasSuffix(name, ".tar.gz")) ||
					strings.HasPrefix(name, "viya-caddy-extract-") {
					_ = os.RemoveAll(filepath.Join(dataDir, name))
				}
			}
		}
	}
	if binDir != "" {
		if entries, err := os.ReadDir(binDir); err == nil {
			for _, e := range entries {
				name := e.Name()
				if strings.HasPrefix(name, ".caddy-backup-") ||
					strings.HasPrefix(name, ".viya-update-") ||
					strings.HasPrefix(name, ".caddy-engine-version-") {
					_ = os.Remove(filepath.Join(binDir, name))
				}
			}
		}
	}
}

func startCaddyEngineProgressRun() int64 {
	runID := caddyUpdateRunSeq.Add(1)
	caddyEngineProgressMu.Lock()
	caddyEngineProgress = caddyUpdateProgress{
		RunID:   runID,
		Stage:   "正在检查代理引擎版本",
		Percent: 2,
		Active:  true,
		Done:    false,
		Success: false,
	}
	caddyEngineProgressMu.Unlock()
	return runID
}

func setCaddyEngineProgressRun(runID int64, stage string, percent int, warning string, err error) {
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	done := err != nil || percent >= 100
	caddyEngineProgressMu.Lock()
	if runID == 0 {
		runID = caddyEngineProgress.RunID
	}
	caddyEngineProgress = caddyUpdateProgress{
		RunID:   runID,
		Stage:   stage,
		Percent: percent,
		Active:  !done && percent > 0,
		Done:    done,
		Success: done && err == nil,
		Warning: warning,
	}
	if err != nil {
		caddyEngineProgress.Error = err.Error()
	}
	caddyEngineProgressMu.Unlock()
}

func setCaddyEngineProgress(stage string, percent int, err error) {
	setCaddyEngineProgressRun(0, stage, percent, "", err)
}

func currentCaddyEngineProgress() caddyUpdateProgress {
	caddyEngineProgressMu.RLock()
	defer caddyEngineProgressMu.RUnlock()
	return caddyEngineProgress
}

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

func parseCaddyEngineTag(tag string) (nums []int, rev int, ok bool) {
	s := strings.TrimSpace(tag)
	s = strings.TrimPrefix(s, "caddy-")
	s = strings.TrimPrefix(s, "v")
	if s == "" {
		return nil, 0, false
	}
	core := s
	if idx := strings.Index(s, "-r"); idx >= 0 {
		core = s[:idx]
		rStr := s[idx+2:]
		if rStr == "" {
			return nil, 0, false
		}
		n, err := strconv.Atoi(rStr)
		if err != nil || n < 0 {
			return nil, 0, false
		}
		rev = n
	} else if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		core = s[:idx]
	}
	parts := strings.Split(core, ".")
	nums = make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, 0, false
		}
		nums = append(nums, n)
	}
	if len(nums) == 0 {
		return nil, 0, false
	}
	return nums, rev, true
}

func compareCaddyEngineTag(a, b string) int {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == b {
		return 0
	}
	numsA, revA, okA := parseCaddyEngineTag(a)
	numsB, revB, okB := parseCaddyEngineTag(b)
	if !okA && !okB {
		return strings.Compare(a, b)
	}
	if okA && !okB {
		return 1
	}
	if !okA && okB {
		return -1
	}
	for i := 0; i < len(numsA) || i < len(numsB); i++ {
		x, y := 0, 0
		if i < len(numsA) {
			x = numsA[i]
		}
		if i < len(numsB) {
			y = numsB[i]
		}
		if x < y {
			return -1
		}
		if x > y {
			return 1
		}
	}
	if revA < revB {
		return -1
	}
	if revA > revB {
		return 1
	}
	return 0
}

func caddyEngineTagNewer(current, candidate string) bool {
	return compareCaddyEngineTag(current, candidate) < 0
}

func isExecutableModeForOS(goos string, mode os.FileMode) bool {
	if goos == "windows" {
		return true
	}
	return mode&0111 != 0
}

func isExecutableMode(mode os.FileMode) bool {
	return isExecutableModeForOS(runtime.GOOS, mode)
}

func caddyBinaryAvailable(caddyPath string) bool {
	if caddyPath == "" {
		return false
	}
	if strings.ContainsRune(caddyPath, filepath.Separator) || strings.ContainsRune(caddyPath, '/') {
		info, err := os.Stat(caddyPath)
		return err == nil && !info.IsDir() && isExecutableMode(info.Mode())
	}
	_, err := exec.LookPath(caddyPath)
	return err == nil
}

func activeCaddySourceWithDocker(activeBin, baseBin, dataDir string, inDocker bool) string {
	if !caddyBinaryAvailable(activeBin) {
		return "missing"
	}
	if dataDir != "" {
		if filepath.Clean(activeBin) == filepath.Clean(dataDirCaddyBin(dataDir)) {
			return "data_dir"
		}
	}
	if inDocker {
		return "image"
	}
	_ = baseBin
	return "system"
}

func dataDirCaddyBin(dataDir string) string {
	name := "caddy"
	if runtime.GOOS == "windows" {
		name = "caddy.exe"
	}
	return filepath.Join(dataDir, "bin", name)
}

func resolveCaddyBinaryWithDocker(baseBin, dataDir string, inDocker bool) (activePath, activeTag string) {
	if dataDir == "" {
		return baseBin, installedCaddyEngineTag(baseBin)
	}
	dataBin := dataDirCaddyBin(dataDir)
	baseExists := caddyBinaryAvailable(baseBin)
	dataExists := caddyBinaryAvailable(dataBin)
	baseTag := ""
	if baseExists {
		baseTag = installedCaddyEngineTag(baseBin)
	}
	dataTag := ""
	if dataExists {
		dataTag = installedCaddyEngineTag(dataBin)
	}
	if baseExists && dataExists {
		if compareCaddyEngineTag(dataTag, baseTag) > 0 {
			return dataBin, dataTag
		}
		return baseBin, baseTag
	}
	if dataExists {
		return dataBin, dataTag
	}
	if baseExists {
		return baseBin, baseTag
	}
	if inDocker {
		return dataBin, ""
	}
	return baseBin, ""
}

// resolveCaddyBinary selects between the base/image binary and the persistent
// data-directory binary (<dataDir>/bin/caddy). When both exist, the strictly
// newer .caddy-engine-version tag wins; equal tags prefer baseBin so pulling
// a newer Docker image supersedes an older in-volume download.
func resolveCaddyBinary(baseBin, dataDir string) (activePath, activeTag string) {
	return resolveCaddyBinaryWithDocker(baseBin, dataDir, isDockerized())
}

func dirWritable(dir string) bool {
	if dir == "" {
		return false
	}
	f, err := os.CreateTemp(dir, ".viya-write-check-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func nearestExistingDir(dir string) string {
	cur := filepath.Clean(dir)
	for {
		if info, err := os.Stat(cur); err == nil && info.IsDir() {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

func caddyInstallTargetWithDocker(baseBin, dataDir string, inDocker bool) (targetPath, storageMode string) {
	if inDocker {
		return dataDirCaddyBin(dataDir), "data_dir"
	}
	if baseBin != "" && !strings.ContainsRune(baseBin, filepath.Separator) && !strings.ContainsRune(baseBin, '/') {
		if looked, err := exec.LookPath(baseBin); err == nil {
			baseBin = looked
		} else {
			return dataDirCaddyBin(dataDir), "data_dir"
		}
	}
	if baseBin != "" {
		if dir := nearestExistingDir(filepath.Dir(baseBin)); dir != "" && dirWritable(dir) {
			return baseBin, "system"
		}
	}
	return dataDirCaddyBin(dataDir), "data_dir"
}

func caddyInstallTarget(baseBin, dataDir string) (targetPath, storageMode string) {
	return caddyInstallTargetWithDocker(baseBin, dataDir, isDockerized())
}

func canManageCaddyEngine() bool {
	return runtime.GOOS == "linux"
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

func caddyEngineReleaseURL(tag string) string {
	return fmt.Sprintf("https://github.com/%s/%s/releases/tag/%s", updateRepoOwner, updateRepoName, tag)
}

func caddyEngineReleasesPageCandidates() []string {
	direct := fmt.Sprintf("https://github.com/%s/%s/releases", updateRepoOwner, updateRepoName)
	var candidates []string
	if proxy := strings.TrimSpace(os.Getenv("GH_PROXY")); proxy != "" {
		if !strings.HasSuffix(proxy, "/") {
			proxy += "/"
		}
		candidates = append(candidates, proxy+direct)
	}
	candidates = append(candidates,
		"https://ghproxy.net/"+direct,
		"https://gh-proxy.com/"+direct,
		"https://ghfast.top/"+direct,
		direct,
	)
	var out []string
	seen := make(map[string]bool)
	for _, c := range candidates {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

func extractHighestCaddyEngineTagFromHTML(body []byte) string {
	matches := caddyEngineTagHTMLRE.FindAllSubmatch(body, -1)
	var best string
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		tag := string(m[1])
		if _, _, ok := parseCaddyEngineTag(tag); !ok {
			continue
		}
		if best == "" || compareCaddyEngineTag(best, tag) < 0 {
			best = tag
		}
	}
	return best
}

func fetchLatestCaddyEngineAPI(ctx context.Context, apiURL string) (*releaseInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", updateRepoName)
	client := &http.Client{
		Transport: releaseHTTPTransport,
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub 返回状态 %d", resp.StatusCode)
	}
	var releases []struct {
		Tag        string `json:"tag_name"`
		HTMLURL    string `json:"html_url"`
		Body       string `json:"body"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&releases); err != nil {
		return nil, errors.New("无法解析 GitHub 响应")
	}
	var best *releaseInfo
	for _, rel := range releases {
		if rel.Draft || rel.Prerelease || !strings.HasPrefix(rel.Tag, "caddy-v") {
			continue
		}
		if _, _, ok := parseCaddyEngineTag(rel.Tag); !ok {
			continue
		}
		if best == nil || compareCaddyEngineTag(best.Tag, rel.Tag) < 0 {
			htmlURL := rel.HTMLURL
			if htmlURL == "" {
				htmlURL = caddyEngineReleaseURL(rel.Tag)
			}
			best = &releaseInfo{
				Tag:     rel.Tag,
				HTMLURL: htmlURL,
				Body:    rel.Body,
			}
		}
	}
	if best == nil {
		return nil, errors.New("未找到 Caddy 引擎发布记录")
	}
	return best, nil
}

func fetchLatestCaddyEngineTagFromPage(ctx context.Context, pageURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", updateRepoName)
	client := &http.Client{
		Transport: releaseHTTPTransport,
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return "", err
	}
	tag := extractHighestCaddyEngineTagFromHTML(body)
	if tag == "" {
		return "", errors.New("no caddy engine tag found")
	}
	return tag, nil
}

func fetchLatestCaddyEngineReleaseWithFallback(apiURL string, pageCandidates []string, ctxTimeout time.Duration) (*releaseInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ctxTimeout)
	defer cancel()

	apiCtx, apiCancel := context.WithTimeout(ctx, min(ctxTimeout, 4*time.Second))
	rel, apiErr := fetchLatestCaddyEngineAPI(apiCtx, apiURL)
	apiCancel()
	if apiErr == nil && rel != nil {
		return rel, nil
	}

	if len(pageCandidates) == 0 {
		return nil, errors.New("无法连接 GitHub，请检查服务器网络")
	}
	fbCtx, fbCancel := context.WithCancel(ctx)
	defer fbCancel()

	type tagResult struct {
		tag string
		err error
	}
	ch := make(chan tagResult, len(pageCandidates))
	for _, candidate := range pageCandidates {
		go func(u string) {
			tag, err := fetchLatestCaddyEngineTagFromPage(fbCtx, u)
			ch <- tagResult{tag: tag, err: err}
		}(candidate)
	}
	for i := 0; i < len(pageCandidates); i++ {
		select {
		case res := <-ch:
			if res.err == nil && res.tag != "" {
				fbCancel()
				return &releaseInfo{
					Tag:     res.tag,
					HTMLURL: caddyEngineReleaseURL(res.tag),
				}, nil
			}
		case <-ctx.Done():
			return nil, errors.New("无法连接 GitHub，请检查服务器网络")
		}
	}
	return nil, errors.New("无法连接 GitHub，请检查服务器网络")
}

func fetchLatestCaddyEngineRelease(force bool, ctxTimeout time.Duration) (*releaseInfo, error) {
	caddyEngineCacheMu.Lock()
	if !force && caddyEngineCacheRelease != nil && time.Since(caddyEngineCacheAt) < caddyEngineCacheTTL {
		rel := caddyEngineCacheRelease
		caddyEngineCacheMu.Unlock()
		return rel, nil
	}
	if flight := caddyEngineInFlight; flight != nil {
		caddyEngineCacheMu.Unlock()
		timer := time.NewTimer(ctxTimeout)
		defer timer.Stop()
		select {
		case <-flight.done:
			return flight.rel, flight.err
		case <-timer.C:
			return nil, errors.New("无法连接 GitHub，请检查服务器网络")
		}
	}
	flight := &releaseFlight{done: make(chan struct{})}
	caddyEngineInFlight = flight
	apiURL := caddyEngineAPIURL
	pages := caddyEnginePageCandidatesFn()
	caddyEngineCacheMu.Unlock()

	rel, err := fetchLatestCaddyEngineReleaseWithFallback(apiURL, pages, ctxTimeout)
	if err == nil && rel != nil && requiredCaddyEngineTag != "" && caddyEngineTagNewer(rel.Tag, requiredCaddyEngineTag) {
		rel = &releaseInfo{
			Tag:     requiredCaddyEngineTag,
			HTMLURL: caddyEngineReleaseURL(requiredCaddyEngineTag),
		}
	}

	caddyEngineCacheMu.Lock()
	if err == nil && rel != nil {
		caddyEngineCacheRelease = rel
		caddyEngineCacheAt = time.Now()
	}
	flight.rel = rel
	flight.err = err
	caddyEngineInFlight = nil
	close(flight.done)
	caddyEngineCacheMu.Unlock()
	return rel, err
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
		destName := "caddy-new"
		if runtime.GOOS == "windows" {
			destName = "caddy-new.exe"
		}
		destPath := filepath.Join(stageDir, destName)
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

func downloadAndStageCaddyEngine(tag, tempRoot string, progress func(downloaded, total int64)) (string, func(), error) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		tag = requiredCaddyEngineTag
	}
	asset, err := caddyEngineAssetNameFn()
	if err != nil {
		return "", nil, err
	}
	if tempRoot == "" {
		tempRoot = os.TempDir()
	}
	if err := os.MkdirAll(tempRoot, 0700); err != nil {
		return "", nil, errors.New("无法准备引擎临时目录")
	}

	bases := caddyEngineReleaseBasesFn(tag)
	orderedBases, wantSum, gotValidFormat, probeErr := probeReleaseMirrors(bases, asset, 8*time.Second)
	if probeErr != nil {
		if gotValidFormat {
			return "", nil, errors.New("引擎校验文件中找不到当前架构的产物")
		}
		return "", nil, errors.New("无法下载引擎校验文件")
	}
	slog.Info("caddy-engine: mirror probe completed", "tag", tag, "fastest", orderedBases[0], "candidates", len(orderedBases))

	archiveFile, err := os.CreateTemp(tempRoot, "viya-caddy-*.tar.gz")
	if err != nil {
		return "", nil, errors.New("无法创建引擎下载临时文件")
	}
	archivePath := archiveFile.Name()
	_ = archiveFile.Close()
	defer os.Remove(archivePath)

	var verified bool
	var checksumMismatch bool
	for i, base := range orderedBases {
		hasFallback := i < len(orderedBases)-1
		opts := downloadMonitorOptions{
			minSpeedBytesPerSec: 0,                // 取消低速熔断，有数据持续传输不主动中断
			stallTimeout:        45 * time.Second, // 仅在连续 45 秒完全无字节传输时判定卡死切换
			hasFallback:         hasFallback,
		}
		actualSum, dlErr := downloadToFileWithProgressAndSHA256(base+"/"+asset, archivePath, 256<<20, progress, opts)
		if dlErr != nil {
			slog.Warn("caddy-engine: mirror download failed, trying next mirror", "base", base, "error", dlErr)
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
			return "", nil, errors.New("引擎下载文件校验失败，已取消安装")
		}
		return "", nil, errors.New("无法下载 Caddy 引擎，请检查服务器网络")
	}

	stageDir, err := os.MkdirTemp(tempRoot, "viya-caddy-extract-*")
	if err != nil {
		return "", nil, errors.New("无法创建引擎解压临时目录")
	}
	cleanup := func() { _ = os.RemoveAll(stageDir) }

	caddyStage, err := extractCaddyArchiveBinary(archivePath, stageDir)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return caddyStage, cleanup, nil
}

func downloadAndInstallCaddyEngine(caddyPath, tag, tempRoot string, progress func(downloaded, total int64)) error {
	if dir := filepath.Dir(caddyPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("无法创建引擎目录：%w", err)
		}
	}
	caddyStage, cleanup, err := downloadAndStageCaddyEngine(tag, tempRoot, progress)
	if err != nil {
		return err
	}
	defer cleanup()

	if err := replaceExecutableFromFile(caddyPath, caddyStage); err != nil {
		return fmt.Errorf("无法安装 Caddy 引擎：%w", err)
	}
	if err := writeCaddyEngineTag(caddyPath, tag); err != nil {
		slog.Warn("caddy-engine: failed to write engine version marker", "path", caddyEngineMarkerPath(caddyPath), "error", err)
	}
	return nil
}

func backupFileTemp(srcPath string) (string, error) {
	dir := filepath.Dir(srcPath)
	tmp, err := os.CreateTemp(dir, ".caddy-backup-*")
	if err != nil {
		return "", err
	}
	backupPath := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(backupPath)
	if err := os.Link(srcPath, backupPath); err == nil {
		return backupPath, nil
	}

	in, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.OpenFile(backupPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(backupPath)
		return "", err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(backupPath)
		return "", err
	}
	return backupPath, nil
}

func verifyStagedCaddyBinary(ctx context.Context, stagedPath string) error {
	if err := os.Chmod(stagedPath, 0755); err != nil {
		return fmt.Errorf("新版本 Caddy 校验失败，已取消替换：%w", err)
	}
	vCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(vCtx, stagedPath, "version").CombinedOutput()
	if err != nil {
		slog.Warn("caddy-engine: staged binary failed version pre-flight check", "error", err, "output", strings.TrimSpace(string(out)))
		return errors.New("新版本 Caddy 校验失败，已取消替换")
	}
	return nil
}

func (a *App) swapAndRestartCaddyEngine(targetPath, stagedPath, targetTag string) (string, error) {
	baseCtx := a.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if err := verifyStagedCaddyBinary(baseCtx, stagedPath); err != nil {
		return "", err
	}
	if dir := filepath.Dir(targetPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return "", fmt.Errorf("无法创建引擎目录：%w", err)
		}
	}
	prevBin := a.getCaddyBin()
	prevTag := a.getCaddyEngineTag()
	prevMarker := installedCaddyEngineTag(targetPath)
	hadTarget := caddyBinaryAvailable(targetPath)
	wasReady := a.isCaddyReady() && a.caddyAdminUp.Load()

	var backupPath string
	if hadTarget {
		var err error
		backupPath, err = backupFileTemp(targetPath)
		if err != nil {
			return "", fmt.Errorf("无法备份当前 Caddy 引擎：%w", err)
		}
		defer os.Remove(backupPath)
	}

	setCaddyEngineProgress("正在替换代理引擎", 90, nil)
	if err := replaceExecutableFromFile(targetPath, stagedPath); err != nil {
		return "", fmt.Errorf("无法替换 Caddy 引擎：%w", err)
	}
	_ = os.Remove(stagedPath)
	if err := writeCaddyEngineTag(targetPath, targetTag); err != nil {
		slog.Warn("caddy-engine: failed to write engine version marker", "path", caddyEngineMarkerPath(targetPath), "error", err)
	}
	a.setCaddyBin(targetPath, targetTag)

	setCaddyEngineProgress("正在重启代理引擎", 94, nil)
	restartCtx, cancel := context.WithTimeout(baseCtx, 40*time.Second)
	restartErr := a.restartOrStartCaddy(restartCtx)
	cancel()

	if restartErr != nil {
		var recErr *caddyReconcileError
		if errors.As(restartErr, &recErr) && !wasReady {
			slog.Warn("caddy-engine: new engine Admin API is up, keeping engine despite reconcile failure", "target_tag", targetTag, "error", restartErr)
			a.refreshCaddyMetadata()
			return caddyReconcileWarning, nil
		}
		slog.Error("caddy-engine: new engine failed to start, rolling back", "target_tag", targetTag, "error", restartErr)
		if errors.As(restartErr, &recErr) && a.caddyPID.Load() > 0 {
			stopCtx, stopCancel := context.WithTimeout(baseCtx, 10*time.Second)
			if stopErr := a.stopCaddySupervisor(stopCtx); stopErr != nil {
				slog.Warn("caddy-engine: stop before rollback timed out", "error", stopErr)
			}
			stopCancel()
		}
		if hadTarget && backupPath != "" {
			if rbErr := replaceExecutableFromFile(targetPath, backupPath); rbErr != nil {
				slog.Error("caddy-engine: failed to restore backup binary", "error", rbErr)
			}
			if prevMarker != "" {
				_ = writeCaddyEngineTag(targetPath, prevMarker)
			} else {
				_ = os.Remove(caddyEngineMarkerPath(targetPath))
			}
		} else {
			_ = os.Remove(targetPath)
			_ = os.Remove(caddyEngineMarkerPath(targetPath))
		}
		a.setCaddyBin(prevBin, prevTag)
		a.refreshCaddyMetadata()
		if caddyBinaryAvailable(prevBin) {
			rbCtx, rbCancel := context.WithTimeout(baseCtx, 20*time.Second)
			if rbErr := a.restartOrStartCaddy(rbCtx); rbErr != nil {
				slog.Error("caddy-engine: rollback engine restart failed", "error", rbErr)
			}
			rbCancel()
		}
		return "", fmt.Errorf("新版本 Caddy 启动失败，已自动回滚：%w", restartErr)
	}

	a.refreshCaddyMetadata()
	return "", nil
}

func (a *App) caddyEngineStatusHandler(w http.ResponseWriter, r *http.Request) {
	installed := a.caddyInstalled()
	if installed && a.getCaddyVersion() == "" {
		a.refreshCaddyMetadata()
	}
	running := a.caddyPID.Load() > 0
	adminUp := running && a.caddyAdminUp.Load()
	inDocker := isDockerized()
	baseBin := a.getCaddyBaseBin()
	_, storageMode := caddyInstallTargetWithDocker(baseBin, a.dataDir, inDocker)
	activeSource := activeCaddySourceWithDocker(a.getCaddyBin(), baseBin, a.dataDir, inDocker)
	currentTag := a.getCaddyEngineTag()

	status := caddyEngineStatus{
		Installed:      installed,
		Running:        running,
		AdminReady:     adminUp,
		Ready:          adminUp && a.isCaddyReady(),
		CurrentVersion: a.getCaddyVersion(),
		CurrentTag:     currentTag,
		RequiredTag:    requiredCaddyEngineTag,
		InDocker:       inDocker,
		CanManage:      caddyEngineCanManageFn(),
		StorageMode:    storageMode,
		ActiveSource:   activeSource,
	}

	force := r.URL.Query().Get("refresh") == "1"
	rel, err := caddyEngineFetchLatestFn(force, 8*time.Second)
	if err != nil {
		status.Error = err.Error()
		writeJSON(w, http.StatusOK, status)
		return
	}
	status.LatestTag = rel.Tag
	status.ReleaseURL = rel.HTMLURL
	status.Notes = rel.Body
	status.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	if installed {
		compareBase := currentTag
		if compareBase == "" {
			compareBase = requiredCaddyEngineTag
		}
		status.UpdateAvailable = caddyEngineTagNewer(compareBase, rel.Tag)
	}
	writeJSON(w, http.StatusOK, status)
}

func (a *App) caddyEngineUpdateStatusHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, currentCaddyEngineProgress())
}

func (a *App) caddyEngineUpdateHandler(w http.ResponseWriter, r *http.Request) {
	if !updateRunMu.TryLock() {
		fail(w, http.StatusConflict, errors.New("已有更新任务正在进行，请等待完成"))
		return
	}
	defer updateRunMu.Unlock()

	if !caddyEngineCanManageFn() {
		fail(w, http.StatusBadRequest, errors.New("当前运行环境不支持在网页中管理 Caddy 核心（仅支持 Linux）"))
		return
	}

	// Slow downloads can exceed the server's default 120s WriteTimeout.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Minute))

	var req struct {
		Action string `json:"action"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			fail(w, http.StatusBadRequest, errors.New("请求参数无效"))
			return
		}
	}

	installed := a.caddyInstalled()
	action := strings.TrimSpace(strings.ToLower(req.Action))
	if action == "" {
		if installed {
			action = "update"
		} else {
			action = "install"
		}
	}

	runID := startCaddyEngineProgressRun()
	targetTag := ""
	rel, err := caddyEngineFetchLatestFn(false, 8*time.Second)
	if err != nil {
		if !installed || action == "install" || action == "reinstall" {
			targetTag = requiredCaddyEngineTag
			slog.Warn("caddy-engine: version lookup failed, falling back to required tag", "tag", targetTag, "error", err)
		} else {
			setCaddyEngineProgressRun(runID, "检查版本失败", 0, "", err)
			fail(w, http.StatusBadGateway, err)
			return
		}
	} else {
		targetTag = rel.Tag
	}

	targetPath, storageMode := caddyInstallTarget(a.getCaddyBaseBin(), a.dataDir)
	cleanupStaleEngineTempFiles(a.dataDir, filepath.Dir(targetPath))
	slog.Info("caddy-engine: starting web-managed operation", "action", action, "tag", targetTag, "storage_mode", storageMode)

	setCaddyEngineProgressRun(runID, "正在下载代理引擎", 5, "", nil)
	stagedPath, cleanup, err := downloadAndStageCaddyEngine(targetTag, a.dataDir, func(downloaded, total int64) {
		percent := 5
		if total > 0 {
			percent += int(float64(downloaded) / float64(total) * 80)
		}
		setCaddyEngineProgressRun(runID, "正在下载代理引擎", percent, "", nil)
	})
	if err != nil {
		setCaddyEngineProgressRun(runID, "引擎更新失败", 0, "", err)
		fail(w, http.StatusBadGateway, err)
		return
	}
	defer cleanup()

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
	}
	if warning != "" {
		payload["warning"] = warning
	}
	writeJSON(w, http.StatusOK, payload)
}
