package main

import (
	"archive/zip"
	"crypto/rand"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Plan the entire batch before writing. The directory listing in the browser
// can be truncated and cannot know which paths a ZIP will expand into.
type siteUploadEntry struct {
	name     string // relative to the chosen directory
	size     int64
	archive  bool
	dir      bool
	zipIndex int
	header   *multipart.FileHeader
}

func (a *App) uploadSiteFiles(w http.ResponseWriter, r *http.Request) {
	_, root, err := a.loadStaticSite(r)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if !a.underManagedRoot(root) {
		fail(w, 400, errors.New("该站点目录由面板之外管理，请直接上传到那里"))
		return
	}
	deadline := time.Now().Add(30 * time.Minute)
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
	r.Body = http.MaxBytesReader(w, r.Body, siteFileMaxRequest)
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		fail(w, 400, errors.New("上传内容无效（可能过大）"))
		return
	}
	form := r.MultipartForm
	if form == nil || len(form.File["files"]) == 0 {
		fail(w, 400, errors.New("没有上传任何文件"))
		return
	}
	files, paths := form.File["files"], form.Value["paths"]
	if len(files) > siteZipMaxEntries {
		fail(w, 400, errors.New("归档条目过多"))
		return
	}
	query := r.URL.Query()
	dir, mode := query.Get("path"), query.Get("overwrite")
	create := query.Get("create") == "1"
	// A drawer opened before an upgrade sent the directory in the body.
	if !query.Has("path") && len(form.Value["path"]) > 0 {
		dir = form.Value["path"][0]
		if legacy := form.Value["relative_paths"]; len(legacy) > 0 {
			paths, create = legacy, true
		}
	}
	if create {
		if len(files) != 1 || files[0].Size != 0 {
			fail(w, 400, errors.New("上传内容无效（可能过大）"))
			return
		}
		mode = "0"
	}
	target, err := resolveWithinRoot(root, dir)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if err := refuseSymlink(root, target); err != nil {
		fail(w, 400, err)
		return
	}

	var entries []siteUploadEntry
	remainingEntries, remainingBytes := siteZipMaxEntries, int64(siteZipMaxUnpacked)
	for i, header := range files {
		name := filepath.Base(filepath.FromSlash(header.Filename))
		if i < len(paths) && strings.TrimSpace(paths[i]) != "" {
			name = strings.TrimSpace(paths[i])
		}
		if !create && strings.EqualFold(filepath.Ext(name), ".zip") {
			if _, err := resolveWithinRoot(target, name); err != nil {
				fail(w, 400, err)
				return
			}
			// multipart.File implements ReaderAt, including when the form has
			// spilled to disk. Close immediately after planning so large batches
			// never hold more than one ZIP file descriptor open at a time.
			src, err := header.Open()
			if err != nil {
				fail(w, 500, errors.New("无法读取上传文件"))
				return
			}
			batch, planErr := planSiteZip(src, header.Size, remainingEntries, remainingBytes)
			_ = src.Close()
			if planErr != nil {
				fail(w, 400, planErr)
				return
			}
			for j := range batch {
				batch[j].header = header
			}
			cost := max(1, len(batch))
			if cost > remainingEntries {
				fail(w, 400, errors.New("归档条目过多"))
				return
			}
			remainingEntries -= cost
			for _, entry := range batch {
				remainingBytes -= entry.size
			}
			entries = append(entries, batch...)
			continue
		}
		if remainingEntries <= 0 {
			fail(w, 400, errors.New("归档条目过多"))
			return
		}
		remainingEntries--
		entries = append(entries, siteUploadEntry{name: name, size: header.Size, zipIndex: -1, header: header})
	}
	// "ask" returns conflicts without writing even the non-conflicting files.
	// Only an explicit "1" authorizes replacement. Exclusive creation below
	// also protects against files appearing after this check.
	conflicts, err := checkSiteUpload(target, entries, mode, create)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if len(conflicts) != 0 {
		if create {
			fail(w, http.StatusConflict, errors.New("同名文件或目录已存在"))
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{"conflicts": conflicts})
		return
	}
	if err := os.MkdirAll(root, siteMkdirMode); err != nil {
		fail(w, 500, errors.New("无法创建目标目录"))
		return
	}
	siteRoot, err := os.OpenRoot(root)
	if err != nil {
		fail(w, 500, errors.New("无法创建目标目录"))
		return
	}
	defer siteRoot.Close()
	relDir, err := filepath.Rel(root, target)
	if err != nil || (relDir != "." && !filepath.IsLocal(relDir)) {
		fail(w, 400, errors.New("路径无效"))
		return
	}
	dest := siteRoot
	if relDir != "." {
		if err := siteRoot.MkdirAll(relDir, siteMkdirMode); err != nil {
			fail(w, 500, errors.New("无法创建目标目录"))
			return
		}
		sub, err := siteRoot.OpenRoot(relDir)
		if err != nil {
			fail(w, 500, errors.New("无法创建目标目录"))
			return
		}
		defer sub.Close()
		dest = sub
	}

	var (
		openZipHeader *multipart.FileHeader
		openZipFile   multipart.File
		openZipReader *zip.Reader
	)
	closeOpenZip := func() {
		if openZipFile != nil {
			_ = openZipFile.Close()
			openZipFile = nil
		}
		openZipHeader = nil
		openZipReader = nil
	}
	defer closeOpenZip()

	stored, extracted, skipped := 0, 0, 0
	for _, entry := range entries {
		var openFn func() (io.ReadCloser, error)
		if !entry.dir {
			if entry.archive {
				if entry.header != openZipHeader {
					closeOpenZip()
					f, openErr := entry.header.Open()
					if openErr != nil {
						fail(w, 400, errors.New("无法保存归档条目"))
						return
					}
					zr, zipErr := zip.NewReader(f, entry.header.Size)
					if zipErr != nil {
						_ = f.Close()
						fail(w, 400, errors.New("不是有效的 zip 归档"))
						return
					}
					openZipHeader = entry.header
					openZipFile = f
					openZipReader = zr
				}
				if entry.zipIndex < 0 || entry.zipIndex >= len(openZipReader.File) {
					fail(w, 400, errors.New("无法保存归档条目"))
					return
				}
				zf := openZipReader.File[entry.zipIndex]
				openFn = zf.Open
			} else {
				closeOpenZip()
				h := entry.header
				openFn = func() (io.ReadCloser, error) { return h.Open() }
			}
		}
		err := entry.store(dest, openFn, mode == "1")
		if errors.Is(err, os.ErrExist) && mode != "1" {
			if create {
				fail(w, http.StatusConflict, errors.New("同名文件或目录已存在"))
				return
			}
			skipped++
			continue
		}
		if err != nil {
			if entry.archive {
				fail(w, 400, errors.New("无法保存归档条目"))
			} else {
				fail(w, 500, errors.New("无法保存文件"))
			}
			return
		}
		if !entry.dir {
			if entry.archive {
				extracted++
			} else {
				stored++
			}
		}
	}
	writeJSON(w, 201, map[string]any{"stored": stored, "extracted": extracted, "skipped": skipped})
}

func checkSiteUpload(target string, entries []siteUploadEntry, mode string, create bool) ([]string, error) {
	ask := mode == "ask" || create
	var conflicts []string
	seenConflicts := make(map[string]bool)
	for i := range entries {
		entry := &entries[i]
		if !filepath.IsLocal(entry.name) {
			return nil, errors.New("文件名无效")
		}
		full, err := resolveWithinRoot(target, entry.name)
		if err != nil {
			return nil, err
		}
		if full == target && !entry.dir {
			return nil, errors.New("文件名无效")
		}
		if err := refuseSymlink(target, full); err != nil {
			return nil, err
		}
		entry.name, err = filepath.Rel(target, full)
		if err != nil {
			return nil, errors.New("路径无效")
		}
		// Reject uploads whose parent path is already occupied by a regular file
		// before writing earlier entries in the same batch.
		for parent := filepath.Dir(entry.name); parent != "." && parent != ""; parent = filepath.Dir(parent) {
			if st, statErr := os.Lstat(filepath.Join(target, parent)); statErr == nil && !st.IsDir() {
				return nil, errors.New("路径已被同名文件占用")
			}
		}
		st, statErr := os.Lstat(full)
		if statErr == nil {
			if entry.dir && !st.IsDir() {
				return nil, errors.New("路径已被同名文件占用")
			}
			if !entry.dir && st.IsDir() {
				if create {
					rel := filepath.ToSlash(entry.name)
					if !seenConflicts[rel] {
						seenConflicts[rel] = true
						conflicts = append(conflicts, rel)
					}
					continue
				}
				if mode == "ask" || mode == "1" {
					return nil, errors.New("同名目录已存在，无法替换为文件")
				}
				continue
			}
			if ask && !entry.dir {
				rel := filepath.ToSlash(entry.name)
				if !seenConflicts[rel] {
					seenConflicts[rel] = true
					conflicts = append(conflicts, rel)
				}
			}
		}
	}
	return conflicts, nil
}

func planSiteZip(src io.ReaderAt, size int64, maxEntries int, maxBytes int64) ([]siteUploadEntry, error) {
	reader, err := zip.NewReader(src, size)
	if err != nil {
		return nil, errors.New("不是有效的 zip 归档")
	}
	if len(reader.File) > maxEntries {
		return nil, errors.New("归档条目过多")
	}
	entries := make([]siteUploadEntry, 0, len(reader.File))
	for idx, file := range reader.File {
		if file.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("此处不允许使用符号链接")
		}
		if file.UncompressedSize64 > uint64(maxBytes) {
			return nil, errors.New("归档解压后超过大小限制")
		}
		entry := siteUploadEntry{
			name:     file.Name,
			size:     int64(file.UncompressedSize64),
			archive:  true,
			dir:      file.FileInfo().IsDir(),
			zipIndex: idx,
		}
		maxBytes -= entry.size
		entries = append(entries, entry)
	}
	return entries, nil
}

func (entry siteUploadEntry) store(root *os.Root, openFn func() (io.ReadCloser, error), overwrite bool) error {
	if entry.dir || openFn == nil {
		if entry.name == "." {
			return nil
		}
		return root.MkdirAll(entry.name, siteMkdirMode)
	}
	dir := filepath.Dir(entry.name)
	if err := root.MkdirAll(dir, siteMkdirMode); err != nil {
		return err
	}
	src, err := openFn()
	if err != nil {
		return err
	}
	defer src.Close()
	name := entry.name
	mode := os.FileMode(siteFileMode)
	if overwrite {
		// Never truncate a live file. Replace it only after the entire payload
		// (including any ZIP checksum) has been read and the file closed.
		if old, err := root.Lstat(name); err == nil {
			if !old.Mode().IsRegular() {
				return os.ErrInvalid
			}
			mode = old.Mode().Perm()
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		name = filepath.Join(dir, ".viya-upload-"+rand.Text())
	}
	dst, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(dst, io.LimitReader(src, entry.size+1))
	closeErr := dst.Close()
	if copyErr != nil || n != entry.size || closeErr != nil {
		_ = root.Remove(name)
		return errors.New("无法保存文件")
	}
	if overwrite {
		if err := root.Rename(name, entry.name); err != nil {
			_ = root.Remove(name)
			return err
		}
	}
	return nil
}
