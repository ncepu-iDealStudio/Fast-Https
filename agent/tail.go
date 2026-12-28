package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	eventsFile        = "events.jsonl"
	maxEventLineBytes = 2 << 20 // 2 MiB，防止无换行畸形文件触发 ReadBytes OOM
)

// readNewLines 从 offset 读取完整行。
// prefix 优先是文件身份（Unix 的 dev:inode，Windows 的卷和文件索引）。
// 身份变了就从 0 读，哪怕新文件比旧偏移更长。读不到身份时才退回比较文件开头。
// 文件变短（原地截断）时仅从当前文件 0 读，不回扫历史轮转归档。返回新偏移、新的身份或开头标记，以及每一行文本。
func readNewLines(monitorDir string, offset int64, prefix string) (int64, string, []string, error) {
	path := filepath.Join(monitorDir, eventsFile)
	next, identity, lines, replaced, err := readFileLines(path, offset, prefix)
	if err != nil || !replaced || prefix == "" {
		return next, identity, lines, err
	}
	// 停机时可能已经轮转多次。先补读原文件末尾及后续归档，再提交当前文件游标。
	entries, err := os.ReadDir(monitorDir)
	if err != nil {
		return offset, prefix, nil, err
	}
	var suffixes []int
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), eventsFile+".")
		if !ok || !entry.Type().IsRegular() {
			continue
		}
		if n, e := strconv.Atoi(suffix); e == nil && n > 0 && strconv.Itoa(n) == suffix {
			suffixes = append(suffixes, n)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(suffixes)))
	var missed []string
	for _, n := range suffixes {
		_, key, batch, _, err := readFileLines(path+"."+strconv.Itoa(n), offset, prefix)
		if err != nil {
			return offset, prefix, nil, err
		}
		if key == prefix {
			missed = nil
		}
		missed = append(missed, batch...)
	}
	return next, identity, append(missed, lines...), nil
}

func readFileLines(path string, offset int64, prefix string) (int64, string, []string, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return offset, prefix, nil, false, nil
		}
		return offset, prefix, nil, false, err
	}
	if !info.Mode().IsRegular() {
		return offset, prefix, nil, false, fmt.Errorf("events file is a symlink and will not be followed")
	}
	f, err := os.Open(path)
	if err != nil {
		return offset, prefix, nil, false, err
	}
	defer f.Close()
	// 使用已打开句柄的 f.Stat() 获取大小，消除 Lstat->Open 之间的轮转 TOCTOU。
	finfo, err := f.Stat()
	if err != nil {
		return offset, prefix, nil, false, err
	}
	id, hasID := fileIdentity(f)
	replaced := false
	if hasID {
		replaced = prefix != "" && prefix != id
		prefix = id
	} else if hashReplaced, _, err := fileReplaced(f, prefix); err != nil {
		return offset, prefix, nil, false, err
	} else {
		replaced = hashReplaced
	}
	if replaced || finfo.Size() < offset {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return offset, prefix, nil, false, err
	}
	r := bufio.NewReader(f)
	var lines []string
	for {
		line, complete, err := readBoundedLine(r, maxEventLineBytes)
		if complete {
			offset += int64(len(line))
			text := string(line[:len(line)-1])
			if len(text) > 0 && text[len(text)-1] == '\r' {
				text = text[:len(text)-1]
			}
			if text != "" {
				lines = append(lines, text)
			}
		}
		if err == io.EOF {
			if !hasID {
				if next, err := prefixOf(f); err == nil {
					if next != "" {
						prefix = next
					} else if replaced {
						prefix = ""
					}
				}
			}
			return offset, prefix, lines, replaced, nil
		}
		if err != nil {
			return offset, prefix, lines, replaced, err
		}
	}
}

// readBoundedLine 最多读取 maxBytes 字节以查找 '\n'；超长行丢弃并跳过至行尾，防止 OOM。
func readBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var buf []byte
	exceeded := false
	for {
		frag, err := r.ReadSlice('\n')
		if !exceeded {
			if len(buf)+len(frag) > maxBytes {
				exceeded = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			if err == io.EOF {
				return buf, false, io.EOF
			}
			return nil, false, err
		}
		if exceeded {
			return []byte("\n"), true, nil
		}
		return buf, len(buf) > 0 && buf[len(buf)-1] == '\n', nil
	}
}

func fileReplaced(f *os.File, prefix string) (bool, string, error) {
	if prefix == "" {
		return false, "", nil
	}
	n, sum, err := splitPrefix(prefix)
	if err != nil {
		return true, "", nil
	}
	got, err := hashFirst(f, n)
	if err != nil {
		return true, "", nil
	}
	return got != sum, got, nil
}

func prefixOf(f *os.File) (string, error) {
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	n := int(info.Size())
	if n > 64 {
		n = 64
	}
	if n == 0 {
		return "", nil
	}
	sum, err := hashFirst(f, n)
	if err != nil {
		return "", err
	}
	return strconv.Itoa(n) + ":" + sum, nil
}

func splitPrefix(prefix string) (int, string, error) {
	nText, sum, ok := strings.Cut(prefix, ":")
	if !ok {
		return 0, "", fmt.Errorf("bad prefix")
	}
	n, err := strconv.Atoi(nText)
	if err != nil || n < 1 {
		return 0, "", fmt.Errorf("bad prefix")
	}
	return n, sum, nil
}

func hashFirst(f *os.File, n int) (string, error) {
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, 0); err != nil {
		return "", err
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:8]), nil
}
