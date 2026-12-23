package sshproxy

import (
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
	Type    string `json:"type"`
	ID      string `json:"id"`
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Content string `json:"content"`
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

// Handle executes a read-only file request and returns the JSON object
// to send back on the WebSocket. Only file.list and file.read exist.
func (s *sftpSession) Handle(reqType, id, rawPath string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.openLocked(); err != nil {
		return fileErr(id, "sftp_unavailable", "无法打开 SFTP 子系统（设备可能未安装/启用 SFTP）: "+err.Error())
	}
	switch reqType {
	case "file.list":
		return s.listLocked(id, rawPath)
	case "file.read":
		return s.readLocked(id, rawPath)
	default:
		return fileErr(id, "bad_request", "不支持的文件操作")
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
	return fileReadResult{Type: "file.read.result", ID: id, Path: clean, Size: int64(len(data)), Content: string(data)}
}
