package sshproxy

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	maxFileEntries = 1000
	maxFilePreview = 256 * 1024
)

// sftpSession lazily opens one SFTP subsystem on the already
// authenticated SSH client. File operations are serialized and never
// touch the terminal data stream.
type sftpSession struct {
	sshClient *ssh.Client
	mu        sync.Mutex
	client    *sftp.Client
}

func newSFTPSession(client *ssh.Client) *sftpSession {
	return &sftpSession{sshClient: client}
}

func (s *sftpSession) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil {
		_ = s.client.Close()
		s.client = nil
	}
}

type fileListEntry struct {
	Name        string `json:"name"`
	IsDir       bool   `json:"is_dir"`
	IsSymlink   bool   `json:"is_symlink,omitempty"`
	Target      string `json:"target,omitempty"`
	Size        int64  `json:"size"`
	Modified    int64  `json:"modified"`
	Permissions string `json:"permissions"`
}

type fileListResult struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Path      string          `json:"path"`
	Parent    string          `json:"parent"`
	Home      string          `json:"home"`
	Total     int             `json:"total"`
	Truncated bool            `json:"truncated"`
	Entries   []fileListEntry `json:"entries"`
}

type fileReadResult struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
	SHA256   string `json:"sha256"`
	Content  string `json:"content"`
}

type fileSaveResult struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
	SHA256   string `json:"sha256"`
	Created  bool   `json:"created"`
}

// fileRequest carries text/control fields for read-only file.list/read and
// the explicit text-save operations file.write/file.create.
type fileRequest struct {
	Type     string
	ID       string
	Path     string
	Content  string
	BaseHash string
}

type fileError struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func fileErr(id, code, message string) fileError {
	return fileError{Type: "file.error", ID: id, Code: code, Message: message}
}

func (s *sftpSession) openLocked() error {
	if s.client != nil {
		return nil
	}
	c, err := sftp.NewClient(s.sshClient)
	if err != nil {
		return err
	}
	s.client = c
	return nil
}

// Handle executes a file request and returns the JSON object to send back
// on the WebSocket. Supported operations: list/read and owner-permission
// text save (write existing / create new). There is no delete/upload API.
func (s *sftpSession) Handle(req fileRequest) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.openLocked(); err != nil {
		return fileErr(req.ID, "sftp_unavailable", "无法打开 SFTP 子系统（设备可能未安装/启用 SFTP）: "+err.Error())
	}
	switch req.Type {
	case "file.list":
		return s.listLocked(req.ID, req.Path)
	case "file.read":
		return s.readLocked(req.ID, req.Path)
	case "file.write":
		return s.writeLocked(req)
	case "file.create":
		return s.createLocked(req)
	default:
		return fileErr(req.ID, "bad_request", "不支持的文件操作")
	}
}

func cleanRemotePath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if strings.ContainsRune(raw, 0) {
		return "", errors.New("path contains NUL")
	}
	if raw == "" {
		return "", nil
	}
	if !strings.HasPrefix(raw, "/") {
		raw = "/" + raw
	}
	return path.Clean(raw), nil
}

func (s *sftpSession) homeLocked() string {
	wd, err := s.client.Getwd()
	if err != nil || wd == "" {
		return "/"
	}
	wd = path.Clean(wd)
	if !strings.HasPrefix(wd, "/") {
		wd = "/" + wd
	}
	return wd
}

func (s *sftpSession) listLocked(id, rawPath string) any {
	home := s.homeLocked()
	clean, err := cleanRemotePath(rawPath)
	if err != nil {
		return fileErr(id, "bad_request", err.Error())
	}
	if clean == "" {
		clean = home
	}
	infos, err := s.client.ReadDir(clean)
	if err != nil {
		code := "file_error"
		if os.IsNotExist(err) {
			code = "not_found"
		}
		return fileErr(id, code, fmt.Sprintf("无法读取目录 %s: %v", clean, err))
	}
	sort.Slice(infos, func(i, j int) bool {
		if infos[i].IsDir() != infos[j].IsDir() {
			return infos[i].IsDir()
		}
		return strings.ToLower(infos[i].Name()) < strings.ToLower(infos[j].Name())
	})
	total := len(infos)
	truncated := false
	if len(infos) > maxFileEntries {
		infos = infos[:maxFileEntries]
		truncated = true
	}
	res := fileListResult{
		Type: "file.list.result", ID: id, Path: clean, Parent: path.Dir(clean),
		Home: home, Total: total, Truncated: truncated,
		Entries: make([]fileListEntry, 0, len(infos)),
	}
	for _, fi := range infos {
		full := path.Join(clean, fi.Name())
		isLink := fi.Mode()&os.ModeSymlink != 0
		isDir := fi.IsDir()
		target := ""
		if isLink {
			if t, err := s.client.ReadLink(full); err == nil {
				target = t
			}
			if st, err := s.client.Stat(full); err == nil {
				isDir = st.IsDir()
			}
		}
		res.Entries = append(res.Entries, fileListEntry{
			Name: fi.Name(), IsDir: isDir, IsSymlink: isLink, Target: target,
			Size: fi.Size(), Modified: fi.ModTime().Unix(),
			Permissions: fmt.Sprintf("%04o", fi.Mode().Perm()),
		})
	}
	return res
}

func looksBinary(data []byte) bool {
	if !utf8.Valid(data) {
		return true
	}
	limit := len(data)
	if limit > 8192 {
		limit = 8192
	}
	for _, b := range data[:limit] {
		if b == 0 {
			return true
		}
	}
	return false
}

func (s *sftpSession) readLocked(id, rawPath string) any {
	clean, err := cleanRemotePath(rawPath)
	if err != nil || clean == "" {
		return fileErr(id, "bad_request", "必须提供文件路径")
	}
	fi, err := s.client.Stat(clean)
	if err != nil {
		code := "file_error"
		if os.IsNotExist(err) {
			code = "not_found"
		}
		return fileErr(id, code, fmt.Sprintf("无法读取文件 %s: %v", clean, err))
	}
	if fi.IsDir() {
		return fileErr(id, "is_directory", "这是一个目录，不能作为文本文件预览")
	}
	if fi.Size() > maxFilePreview {
		return fileErr(id, "file_too_large", fmt.Sprintf("文件大小为 %d 字节，超过 %d 字节预览上限；请在终端使用 less / tail / scp 查看", fi.Size(), maxFilePreview))
	}
	f, err := s.client.Open(clean)
	if err != nil {
		return fileErr(id, "file_error", fmt.Sprintf("无法打开文件 %s: %v", clean, err))
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFilePreview+1))
	if err != nil {
		return fileErr(id, "file_error", "读取文件失败: "+err.Error())
	}
	if len(data) > maxFilePreview {
		return fileErr(id, "file_too_large", fmt.Sprintf("文件超过 %d 字节预览上限", maxFilePreview))
	}
	if looksBinary(data) {
		return fileErr(id, "binary_file", "检测到二进制或非 UTF-8 文件，已拒绝文本预览")
	}
	return fileReadResult{
		Type: "file.read.result", ID: id, Path: clean, Size: int64(len(data)),
		Modified: fi.ModTime().Unix(), SHA256: hashBytes(data), Content: string(data),
	}
}

func hashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:])
}

func validateTextContent(id, content string) ([]byte, *fileError) {
	data := []byte(content)
	if len(data) > maxFilePreview {
		fe := fileErr(id, "file_too_large", fmt.Sprintf("文本内容为 %d 字节，超过 %d 字节编辑上限", len(data), maxFilePreview))
		return nil, &fe
	}
	if strings.ContainsRune(content, 0) || !utf8.Valid(data) {
		fe := fileErr(id, "binary_file", "只能保存 UTF-8 文本内容，检测到 NUL 或无效编码")
		return nil, &fe
	}
	return data, nil
}

func missingCode(err error) string {
	if os.IsNotExist(err) {
		return "not_found"
	}
	return "file_error"
}

// writeLocked saves an existing text file. BaseHash, when present, is the
// SHA-256 returned by the read that opened the editor: a mismatch means the
// file changed on the device and the write is refused as a conflict.
func (s *sftpSession) writeLocked(req fileRequest) any {
	clean, err := cleanRemotePath(req.Path)
	if err != nil || clean == "" {
		return fileErr(req.ID, "bad_request", "必须提供文件路径")
	}
	data, verr := validateTextContent(req.ID, req.Content)
	if verr != nil {
		return *verr
	}
	fi, err := s.client.Stat(clean)
	if err != nil {
		return fileErr(req.ID, missingCode(err), fmt.Sprintf("无法读取待保存文件 %s: %v", clean, err))
	}
	if fi.IsDir() {
		return fileErr(req.ID, "is_directory", "这是一个目录，不能作为文本文件保存")
	}
	if fi.Size() > maxFilePreview {
		return fileErr(req.ID, "file_too_large", fmt.Sprintf("现有文件 %d 字节，超过 %d 字节编辑上限；请用终端或 scp 处理", fi.Size(), maxFilePreview))
	}
	// Read the current content for binary validation and conflict detection;
	// it is also kept briefly in memory for best-effort rollback.
	f, err := s.client.Open(clean)
	if err != nil {
		return fileErr(req.ID, "file_error", fmt.Sprintf("无法打开文件 %s: %v", clean, err))
	}
	old, rerr := io.ReadAll(io.LimitReader(f, maxFilePreview+1))
	_ = f.Close()
	if rerr != nil {
		return fileErr(req.ID, "file_error", "读取现有文件失败: "+rerr.Error())
	}
	if len(old) > maxFilePreview {
		return fileErr(req.ID, "file_too_large", fmt.Sprintf("现有文件超过 %d 字节编辑上限", maxFilePreview))
	}
	if req.BaseHash != "" && !strings.EqualFold(req.BaseHash, hashBytes(old)) {
		return fileErr(req.ID, "conflict", "文件在打开后已被修改；请重新载入确认后再保存")
	}
	if looksBinary(old) {
		return fileErr(req.ID, "binary_file", "现有文件是二进制或非 UTF-8 文本，不能在此编辑")
	}
	w, err := s.client.OpenFile(clean, os.O_WRONLY|os.O_TRUNC)
	if err != nil {
		return fileErr(req.ID, "file_error", fmt.Sprintf("没有权限写入 %s: %v", clean, err))
	}
	n, werr := w.Write(data)
	cerr := w.Close()
	if werr != nil || cerr != nil || n != len(data) {
		// Best effort: put the previous text back so a failed save does not
		// silently leave a truncated/partial file.
		if rf, rerr := s.client.OpenFile(clean, os.O_WRONLY|os.O_TRUNC); rerr == nil {
			_, _ = rf.Write(old)
			_ = rf.Close()
		}
		detail := werr
		if detail == nil {
			detail = cerr
		}
		if detail == nil {
			detail = fmt.Errorf("short write (%d/%d bytes)", n, len(data))
		}
		return fileErr(req.ID, "file_error", "保存失败: "+detail.Error())
	}
	modified := fi.ModTime().Unix()
	if st, serr := s.client.Stat(clean); serr == nil {
		modified = st.ModTime().Unix()
	}
	return fileSaveResult{
		Type: "file.save.result", ID: req.ID, Path: clean, Size: int64(len(data)),
		Modified: modified, SHA256: hashBytes(data), Created: false,
	}
}

// createLocked creates a brand-new text file with O_EXCL semantics. It never
// overwrites an existing path and does not create directories.
func (s *sftpSession) createLocked(req fileRequest) any {
	clean, err := cleanRemotePath(req.Path)
	if err != nil || clean == "" || clean == "/" || strings.HasSuffix(req.Path, "/") {
		return fileErr(req.ID, "bad_request", "必须提供有效的新文件路径（不能是目录）")
	}
	data, verr := validateTextContent(req.ID, req.Content)
	if verr != nil {
		return *verr
	}
	if _, err := s.client.Stat(clean); err == nil {
		return fileErr(req.ID, "already_exists", "同名文件已存在，请换一个名称或直接打开编辑")
	} else if !os.IsNotExist(err) {
		return fileErr(req.ID, "file_error", fmt.Sprintf("无法检查目标路径 %s: %v", clean, err))
	}
	w, err := s.client.OpenFile(clean, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		if os.IsExist(err) {
			return fileErr(req.ID, "already_exists", "同名文件已存在，请换一个名称或直接打开编辑")
		}
		return fileErr(req.ID, "file_error", fmt.Sprintf("无法新建 %s: %v", clean, err))
	}
	n, werr := w.Write(data)
	cerr := w.Close()
	if werr != nil || cerr != nil || n != len(data) {
		_ = s.client.Remove(clean)
		detail := werr
		if detail == nil {
			detail = cerr
		}
		if detail == nil {
			detail = fmt.Errorf("short write (%d/%d bytes)", n, len(data))
		}
		return fileErr(req.ID, "file_error", "新建文件失败: "+detail.Error())
	}
	modified := int64(0)
	if st, serr := s.client.Stat(clean); serr == nil {
		modified = st.ModTime().Unix()
	}
	return fileSaveResult{
		Type: "file.save.result", ID: req.ID, Path: clean, Size: int64(len(data)),
		Modified: modified, SHA256: hashBytes(data), Created: true,
	}
}
