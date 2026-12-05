// Package workspace maintains stable conversation directories and bounded file access.
package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/process"
)

var excluded = map[string]bool{".git": true, "node_modules": true, ".env": true, ".ssh": true, ".aws": true, ".azure": true, ".npmrc": true, ".pypirc": true, ".netrc": true, ".git-credentials": true, "state": true, "dist": true, ".claude": true, ".codex": true, ".gemini": true}

type seedLimit struct {
	files int
	bytes int64
}

func seedTree(source, target string, limit *seedLimit) error {
	return seedTreeContext(context.Background(), source, target, limit)
}
func seedTreeContext(ctx context.Context, source, target string, limit *seedLimit) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	in, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenRoot(target)
	if err != nil {
		return err
	}
	defer out.Close()
	return seedDirectory(ctx, in, out, ".", limit, 0)
}
func seedDirectory(ctx context.Context, source, target *os.Root, path string, limit *seedLimit, depth int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > 256 {
		return errors.New("workspace seed directory nesting exceeds limit")
	}
	dir, err := source.Open(path)
	if err != nil {
		return err
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := strings.ToLower(entry.Name())
		if excluded[name] || strings.HasPrefix(name, ".env.") {
			continue
		}
		relative := filepath.Join(path, entry.Name())
		st, err := source.Lstat(relative)
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if st.IsDir() {
			if err = target.MkdirAll(relative, 0700); err != nil {
				return err
			}
			if err = seedDirectory(ctx, source, target, relative, limit, depth+1); err != nil {
				return err
			}
		} else if st.Mode().IsRegular() {
			limit.files++
			limit.bytes += st.Size()
			if limit.files > 20000 || limit.bytes > 512<<20 {
				return errors.New("workspace seed exceeds limit")
			}
			if err = copySeedFile(ctx, source, target, relative, st.Mode().Perm(), st.Size()); err != nil {
				return err
			}
		}
	}
	return nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
func copySeedFile(ctx context.Context, source, target *os.Root, path string, mode os.FileMode, limit int64) error {
	in, err := source.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("seed source is no longer a regular file")
	}
	// Both roots stay bound to open directory handles. Existing destination links
	// and source replacements cannot redirect a retry outside those directories.
	out, err := target.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, contextReader{ctx: ctx, reader: io.LimitReader(in, limit+1)})
	closeErr := out.Close()
	if err != nil {
		return err
	}
	if n > limit {
		return errors.New("source grew beyond file limit")
	}
	return closeErr
}
func physicalDirectory(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}
func ownDirectory(path, expected string) error {
	actual, err := physicalDirectory(path)
	if err != nil {
		return err
	}
	if !core.Inside(expected, actual) || !core.Inside(actual, expected) {
		return errors.New("conversation storage directory was redirected")
	}
	return nil
}

// InheritedConfig returns the live user home and Claude configuration
// directory used by nativeConfig "inherit". override reports whether
// CLAUDE_CONFIG_DIR selected the directory explicitly.
func InheritedConfig() (home, dir string, override bool, err error) {
	home, err = os.UserHomeDir()
	if err != nil {
		return "", "", false, err
	}
	home, err = physicalDirectory(home)
	if err != nil {
		return "", "", false, err
	}
	dir, override, err = NativeProfile("claude", home)
	return home, dir, override, err
}

func profileDirectory(harness, home string) string {
	switch harness {
	case "claude", "":
		return filepath.Join(home, ".claude")
	case "codex":
		return filepath.Join(home, ".codex")
	case "agy":
		return filepath.Join(home, ".gemini", "antigravity-cli")
	}
	return ""
}

// NativeProfile locates an existing inherited CLI profile without reading its credentials.
func NativeProfile(harness, home string) (dir string, override bool, err error) {
	dir = profileDirectory(harness, home)
	if home == "" || dir == "" {
		return "", false, errors.New("unknown native profile or user home")
	}
	overrideEnv := ""
	switch harness {
	case "", "claude":
		overrideEnv = "CLAUDE_CONFIG_DIR"
	case "codex":
		overrideEnv = "CODEX_HOME"
	case "agy":
		overrideEnv = "ANTIGRAVITY_APP_DATA_DIR"
	}
	if value := os.Getenv(overrideEnv); overrideEnv != "" && strings.TrimSpace(value) != "" {
		dir, override = value, true
	}
	dir, err = physicalDirectory(dir)
	if err != nil {
		return "", false, fmt.Errorf("%s config directory must exist for inherited configuration", harness)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", false, fmt.Errorf("%s config directory must be a directory", harness)
	}
	return dir, override, nil
}

func inherited(w core.Workspace, harness string) (core.Workspace, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return w, err
	}
	home, err = physicalDirectory(home)
	if err != nil {
		return w, err
	}
	dir, override, err := NativeProfile(harness, home)
	if err != nil {
		return w, err
	}
	w.Home = home
	w.ConfigDir = dir
	w.NativeConfig = "inherit"
	w.ConfigDirOverride = override
	return w, nil
}

// PhysicalDirectory resolves an existing path to its physical form. Callers
// use it before comparing an adopted working directory with configured roots.
func PhysicalDirectory(path string) (string, error) { return physicalDirectory(path) }

var prepareLocks sync.Map

// lockPrepare serializes preparation of one shared room directory. Waiting
// honors ctx so a cancelled topic does not wait for another topic's seed copy.
func lockPrepare(ctx context.Context, root string) (func(), error) {
	value, _ := prepareLocks.LoadOrStore(root, make(chan struct{}, 1))
	slot := value.(chan struct{})
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// migrateTopicAttachments moves per-topic attachment directories from the
// earlier inbound/topics/<id> layout, nested inside the chat's own attachment
// directory, to the sibling topic-inbound/<id> layout. Only real directories
// move, never over a different target. A failed migration stops preparation:
// leftover topic uploads must not become the chat room's own attachments.
// The caller holds the room's preparation lock and supplies its canonical root
// from PrepareContext; directory aliases are resolved before this boundary.
func migrateTopicAttachments(ctx context.Context, root string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	legacy := filepath.Join(root, "inbound", "topics")
	info, err := os.Lstat(legacy)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot inspect legacy topic attachments: %w", err)
	}
	if !info.IsDir() {
		return errors.New("legacy topic attachment directory was replaced")
	}
	entries, err := os.ReadDir(legacy)
	if err != nil {
		return fmt.Errorf("cannot list legacy topic attachments: %w", err)
	}
	target := filepath.Join(root, core.TopicInbound)
	if err = os.MkdirAll(target, 0700); err != nil {
		return fmt.Errorf("cannot prepare topic attachment migration: %w", err)
	}
	if err = ownDirectory(target, target); err != nil {
		return err
	}
	for _, entry := range entries {
		if err = ctx.Err(); err != nil {
			return err
		}
		source := filepath.Join(legacy, entry.Name())
		st, e := os.Lstat(source)
		if e != nil {
			return fmt.Errorf("cannot inspect a legacy topic attachment directory: %w", e)
		}
		if !st.IsDir() {
			return errors.New("legacy topic attachments contain an unexpected entry")
		}
		files, e := os.ReadDir(source)
		if e != nil {
			return fmt.Errorf("cannot list a legacy topic attachment directory: %w", e)
		}
		for _, file := range files {
			st, e := os.Lstat(filepath.Join(source, file.Name()))
			if e != nil {
				return e
			}
			if !st.Mode().IsRegular() {
				return errors.New("legacy topic attachments contain a non-regular file")
			}
		}
		destination := filepath.Join(target, entry.Name())
		st, e = os.Lstat(destination)
		if errors.Is(e, os.ErrNotExist) {
			if err = os.Rename(source, destination); err != nil {
				return fmt.Errorf("cannot move legacy topic attachments: %w", err)
			}
			continue
		}
		if e != nil {
			return e
		}
		if !st.IsDir() {
			return errors.New("topic attachment migration target is not a directory")
		}
		// An earlier partial migration already created the target: merge
		// file by file, retaining both copies if their contents disagree.
		for _, file := range files {
			if err = ctx.Err(); err != nil {
				return err
			}
			from, to := filepath.Join(source, file.Name()), filepath.Join(destination, file.Name())
			if _, e := os.Lstat(to); errors.Is(e, os.ErrNotExist) {
				if err = os.Rename(from, to); err != nil {
					return fmt.Errorf("cannot migrate a legacy topic attachment: %w", err)
				}
			} else if e != nil {
				return e
			} else {
				same, e := sameAttachmentContents(ctx, from, to)
				if e != nil {
					return e
				}
				if !same {
					return errors.New("legacy topic attachment conflicts with its migration target; both copies were kept")
				}
				if err = os.Remove(from); err != nil {
					return fmt.Errorf("cannot remove a migrated duplicate attachment: %w", err)
				}
			}
		}
		if err = os.Remove(source); err != nil {
			return fmt.Errorf("cannot finish legacy topic attachment migration: %w", err)
		}
	}
	if err = os.Remove(legacy); err != nil {
		return fmt.Errorf("cannot finish legacy topic attachment migration: %w", err)
	}
	return nil
}

func sameAttachmentContents(ctx context.Context, first, second string) (bool, error) {
	digest := func(path string) ([]byte, error) {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("topic attachment migration target is not a regular file")
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		hash := sha256.New()
		if _, err = io.Copy(hash, contextReader{ctx: ctx, reader: file}); err != nil {
			return nil, err
		}
		return hash.Sum(nil), nil
	}
	a, err := digest(first)
	if err != nil {
		return false, err
	}
	b, err := digest(second)
	return string(a) == string(b), err
}
func Prepare(c core.Config, room core.Room, session core.Session, p core.Project) (core.Workspace, error) {
	return PrepareContext(context.Background(), c, room, session, p)
}

// PrepareContext preserves the durable room layout while allowing shutdown to
// cancel seed copies and Git initialization before a native session is started.
func PrepareContext(ctx context.Context, c core.Config, room core.Room, session core.Session, p core.Project) (core.Workspace, error) {
	if err := ctx.Err(); err != nil {
		return core.Workspace{}, err
	}
	rooms := filepath.Join(c.DataDir, "rooms")
	if err := os.MkdirAll(rooms, 0700); err != nil {
		return core.Workspace{}, err
	}
	rooms, err := physicalDirectory(rooms)
	if err != nil {
		return core.Workspace{}, err
	}
	// Topic bindings change only Work; managed state and native HOME retain
	// the chat layout so existing session and attachment identities stay valid.
	root := filepath.Join(rooms, core.Hash(room.WorkspaceKey())[:32])
	// Topics of one chat can start concurrently; serialize only preparation so
	// seed copies and Git initialization run once per shared directory.
	unlock, err := lockPrepare(ctx, root)
	if err != nil {
		return core.Workspace{}, err
	}
	defer unlock()
	if err = os.MkdirAll(root, 0700); err != nil {
		return core.Workspace{}, err
	}
	if err = ownDirectory(root, root); err != nil {
		return core.Workspace{}, err
	}
	if err = migrateTopicAttachments(ctx, root); err != nil {
		return core.Workspace{}, err
	}
	w := core.Workspace{Root: root, Work: filepath.Join(root, "workspace"), Home: filepath.Join(root, "home"), Inbound: room.AttachmentDir(root), NativeConfig: "isolated", ConfigDirOverride: true}
	harness := session.Harness
	if harness == "" {
		harness = "claude"
	} // Migrated native IDs always identify Claude sessions.
	if harness == "codex" || harness == "agy" {
		w.Home = filepath.Join(root, harness+"-home")
	}
	w.ConfigDir = profileDirectory(harness, w.Home)
	if w.ConfigDir == "" {
		return w, errors.New("unknown native harness")
	}
	cwd := room.WorkingDirectory(p)
	if cwd != "" {
		work, err := physicalDirectory(cwd)
		if err != nil {
			return w, err
		}
		st, err := os.Stat(work)
		if err != nil || !st.IsDir() {
			return w, errors.New("project cwd must be an existing directory")
		}
		if core.Inside(rooms, work) || core.Inside(work, rooms) {
			return w, errors.New("project cwd and conversation state must not overlap")
		}
		w.Work = work
	}
	for _, dir := range []string{w.Work, w.Home, w.Inbound} {
		if err = ctx.Err(); err != nil {
			return w, err
		}
		if err = os.MkdirAll(dir, 0700); err != nil {
			return w, err
		}
		if dir != w.Work || cwd == "" {
			if err = ownDirectory(dir, dir); err != nil {
				return w, err
			}
		}
	}
	if cwd == "" {
		marker := filepath.Join(root, "seeded")
		markerInfo, markerErr := os.Lstat(marker)
		if markerErr == nil && !markerInfo.Mode().IsRegular() {
			return w, errors.New("invalid workspace seed marker")
		}

		if markerErr != nil && !errors.Is(markerErr, os.ErrNotExist) {
			return w, markerErr
		}
		if errors.Is(markerErr, os.ErrNotExist) {
			if p.SeedDir != "" {
				source, e := physicalDirectory(p.SeedDir)
				if e != nil {
					return w, e
				}
				if core.Inside(source, root) || core.Inside(root, source) {
					return w, errors.New("seedDir and state directory must not overlap")
				}
				if e = seedTreeContext(ctx, source, w.Work, &seedLimit{}); e != nil {
					return w, e
				}
			}
			if p.TrustedConfigDir != "" {
				source, e := physicalDirectory(p.TrustedConfigDir)
				if e != nil {
					return w, e
				}
				if core.Inside(source, root) || core.Inside(root, source) {
					return w, errors.New("trustedConfigDir and state directory must not overlap")
				}
				local := filepath.Join(w.Work, ".claude")
				if e = os.MkdirAll(local, 0700); e != nil {
					return w, e
				}
				if e = ownDirectory(local, local); e != nil {
					return w, e
				}
				if e = seedTreeContext(ctx, source, local, &seedLimit{}); e != nil {
					return w, e
				}
			}
			if p.SeedDir != "" {
				if err = initGit(ctx, w); err != nil {
					return w, err
				}
			}
			if err = ctx.Err(); err != nil {
				return w, err
			}
			markerFile, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return w, err
			}
			_, writeErr := markerFile.WriteString("1\n")
			closeErr := markerFile.Close()
			if writeErr != nil {
				return w, writeErr
			}
			if closeErr != nil {
				return w, closeErr
			}
		}
	}
	if err = ctx.Err(); err != nil {
		return w, err
	}
	if p.NativeConfig == "inherit" {
		return inherited(w, harness)
	}
	return w, nil
}
func initGit(parent context.Context, w core.Workspace) error {
	template := filepath.Join(w.Root, "empty-git-template")
	if err := os.MkdirAll(template, 0700); err != nil {
		return err
	}
	null := "/dev/null"
	if runtime.GOOS == "windows" {
		null = "NUL"
	}
	env := []string{}
	for _, key := range []string{"PATH", "SystemRoot", "SYSTEMROOT", "WINDIR", "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL"} {
		if v, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+v)
		}
	}
	env = append(env, "HOME="+w.Root, "USERPROFILE="+w.Root, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+null, "GIT_TEMPLATE_DIR="+template)
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", "-A"}, {"-c", "core.hooksPath=" + template, "-c", "commit.gpgSign=false", "-c", "user.name=Feishu Bot", "-c", "user.email=feishu-bot@example.invalid", "commit", "--allow-empty", "-m", "Project source snapshot"}} {
		ctx, cancel := context.WithTimeout(parent, time.Minute)
		cmd := exec.Command("git", args...)
		cmd.Dir = w.Work
		cmd.Env = env
		err := process.Run(ctx, cmd)
		cancel()
		if err != nil {
			if errors.Is(err, process.ErrUnconfirmed) || parent.Err() != nil {
				return err
			}
			return errors.New("cannot initialize project source baseline")
		}
	}
	return nil
}
func TranslateFile(w core.Workspace, path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(w.Work, path)
	}
	path = filepath.Clean(path)
	if !core.Inside(w.Work, path) {
		return "", errors.New("file outside worker workspace")
	}
	return path, nil
}
func TranslateOutput(w core.Workspace, path string) (string, string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(w.Work, path)
	}
	path = filepath.Clean(path)
	if core.LegacyTopicAttachmentPath(w.Root, path) {
		return "", "", errors.New("legacy topic attachments require a successful migration")
	}
	for _, root := range []string{w.Work, w.Inbound} {
		if root == "" || !core.Inside(root, path) {
			continue
		}
		if root == w.Inbound {
			actual, err := filepath.EvalSymlinks(root)
			rel, valid := core.AttachmentRel(w.Root, w.Inbound)
			expected := filepath.Join(w.Root, rel)
			if err != nil || !valid || !core.Inside(expected, actual) || !core.Inside(actual, expected) {
				return "", "", errors.New("conversation attachment directory was redirected")
			}
		}
		return root, path, nil
	}
	return "", "", errors.New("file outside workspace or current conversation attachments")
}

// Snapshot opens the source through an os.Root, preventing symlink traversal out
// of the authorized directory, and streams to a private, bounded export file.
func Snapshot(root, path, target string, limit int64) error {
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	if !core.Inside(root, path) {
		return errors.New("file outside allowed workspace")
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	in, err := r.Open(rel)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return errors.New("file exceeds export policy")
	}
	if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		out.Close()
		if !ok {
			os.Remove(target)
		}
	}()
	n, err := io.Copy(out, io.LimitReader(in, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return errors.New("file exceeds export policy")
	}
	if err = out.Sync(); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	ok = true
	return nil
}

type LockInfo struct {
	PID       int    `json:"pid"`
	Token     string `json:"token"`
	StartedAt int64  `json:"startedAt"`
}

// ReadLock inspects gateway.lock without removing or modifying it.
func ReadLock(dir string) (LockInfo, error) {
	data, err := os.ReadFile(filepath.Join(dir, "gateway.lock"))
	if err != nil {
		return LockInfo{}, err
	}
	var info LockInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return LockInfo{}, err
	}
	if info.PID <= 0 {
		return LockInfo{}, errors.New("gateway.lock has no valid PID")
	}
	return info, nil
}

// Lock fails closed for live and stale locks. Release is called only after all
// native descendants have been confirmed stopped.
func Lock(dir string) (func() error, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "gateway.lock")
	token := core.NewID()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("data directory is locked; verify its recorded PID before removing a stale gateway.lock")
		}
		return nil, fmt.Errorf("cannot acquire data directory lock: %w", err)
	}
	err = json.NewEncoder(f).Encode(core.Args{"pid": os.Getpid(), "token": token, "startedAt": time.Now().UnixMilli()})
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		return nil, err
	}
	var releaseOnce sync.Once
	var releaseErr error
	release := func() error {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		var v struct {
			Token string `json:"token"`
		}
		if err = json.Unmarshal(data, &v); err != nil {
			return err
		}
		if v.Token != token {
			return errors.New("data directory lock ownership changed")
		}
		return os.Remove(path)
	}
	return func() error { releaseOnce.Do(func() { releaseErr = release() }); return releaseErr }, nil
}
