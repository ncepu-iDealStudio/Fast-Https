package txn

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"fast-https/config"
	"fast-https/infra/files"
)

// FileOps 是配置文件切换用的文件系统，测试可注入失败。
type FileOps interface {
	WriteAtomic(path string, data []byte, perm os.FileMode) error
	ReadFile(path string) ([]byte, error)
	Remove(path string) error
	Rename(oldpath, newpath string) error
	MkdirAll(path string, perm os.FileMode) error
	ReadDir(path string) ([]os.DirEntry, error)
	Writable(dir string) error
}

// OSFiles 是真实文件系统。
type OSFiles struct{}

func (OSFiles) WriteAtomic(path string, data []byte, perm os.FileMode) error {
	return files.WriteAtomic(path, data, perm)
}
func (OSFiles) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }
func (OSFiles) Remove(path string) error             { return os.Remove(path) }
func (OSFiles) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }
func (OSFiles) MkdirAll(path string, perm os.FileMode) error {
	return os.MkdirAll(path, perm)
}
func (OSFiles) ReadDir(path string) ([]os.DirEntry, error) { return os.ReadDir(path) }
func (OSFiles) Writable(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".write-probe-*")
	if err != nil {
		return err
	}
	probe := f.Name()
	_, werr := f.Write([]byte("ok"))
	cerr := f.Close()
	rerr := os.Remove(probe)
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
	}
	return rerr
}

func (e *Engine) files() FileOps {
	if e.Files != nil {
		return e.Files
	}
	return OSFiles{}
}

func isManagedConfigRel(rel, mainBase string) bool {
	if rel == mainBase {
		return true
	}
	return strings.HasPrefix(rel, "conf.d/")
}

func listJSONRel(root, mainBase string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if !config.IsTreeConfigFile(name) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if mainBase != "" && !isManagedConfigRel(relSlash, mainBase) {
			return nil
		}
		out[relSlash] = path
		return nil
	})
	return out, err
}

func livePath(liveMain, rel string) string {
	if filepath.Base(rel) == filepath.Base(liveMain) && !strings.Contains(rel, "/") {
		return liveMain
	}
	return filepath.Join(filepath.Dir(liveMain), filepath.FromSlash(rel))
}

func (e *Engine) switchFiles(liveMain, candRoot string) error {
	fsys := e.files()
	cand, err := listJSONRel(candRoot, filepath.Base(liveMain))
	if err != nil {
		return err
	}
	for rel, from := range cand {
		data, err := fsys.ReadFile(from)
		if err != nil {
			return err
		}
		to := livePath(liveMain, rel)
		perm := os.FileMode(0o644)
		if info, statErr := os.Stat(to); statErr == nil && info.Mode().IsRegular() {
			perm = info.Mode().Perm()
		}
		if err := fsys.WriteAtomic(to, data, perm); err != nil {
			return err
		}
	}
	liveConfd := filepath.Join(filepath.Dir(liveMain), "conf.d")
	entries, err := fsys.ReadDir(liveConfd)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, ent := range entries {
		if ent.IsDir() || !config.IsTreeConfigFile(ent.Name()) {
			continue
		}
		rel := "conf.d/" + ent.Name()
		if _, keep := cand[rel]; keep {
			continue
		}
		if err := fsys.Remove(filepath.Join(liveConfd, ent.Name())); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// backupTree 把线上配置树复制到临时目录，供失败补偿；不落 state。
func (e *Engine) backupTree(liveMain, dest string) error {
	fsys := e.files()
	files, err := listJSONRel(filepath.Dir(liveMain), filepath.Base(liveMain))
	if err != nil {
		return err
	}
	for rel, from := range files {
		data, err := fsys.ReadFile(from)
		if err != nil {
			return err
		}
		to := filepath.Join(dest, filepath.FromSlash(rel))
		if err := fsys.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		if err := fsys.WriteAtomic(to, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) restoreFiles(liveMain, backup string) error {
	if e.RestoreErr != nil {
		return e.RestoreErr
	}
	return e.switchFiles(liveMain, backup)
}
