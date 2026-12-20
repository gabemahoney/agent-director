package codexreadiness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

type Options struct {
	Root        string
	Backup      string
	CodexSource string
	CodexSHA256 string
	Maintenance bool
	Phase       string
	Attempt     string
	Repair      bool
	Imports     []string

	// testRoot is a same-package scheduler seam, never set by the live CLI.
	// Tests pair it with runner.NewRunForTest using the same temporary root.
	testRoot string
}

func (o Options) scopeRoot() string {
	if o.testRoot != "" {
		return o.testRoot
	}
	return runner.VMRoot
}

func (o Options) expectedHome() string {
	return filepath.Join(o.scopeRoot(), "home")
}

func privateRootAt(scope, root string) error {
	if filepath.Dir(root) != scope || filepath.Clean(root) != root {
		return errors.New("run root must be a direct private child of the VM test root")
	}
	_, err := runner.Confined(scope, filepath.Base(root))
	return err
}

// LockCampaign serializes whole phases, including counter reservation and cleanup.
// It never retries a concurrent run or consumes its evidence.
func LockCampaign(root string) (*os.File, error) {
	return lockCampaignAt(runner.VMRoot, root)
}

func lockCampaignAt(scope, root string) (*os.File, error) {
	if err := privateRootAt(scope, root); err != nil {
		return nil, err
	}
	fd, err := unix.Open(filepath.Join(root, "phase.lock"), unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "phase.lock")
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another readiness phase holds this run")
	}
	return f, nil
}

func writeJSON(path string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeExclusive(path, append(b, '\n'), 0600)
}

func writeExclusive(path string, b []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, e := f.Write(b)
	return errors.Join(e, f.Sync(), f.Close())
}

func atomicReplace(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".readiness-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, e := f.Write(b)
	if err = errors.Join(e, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func readJSON(root, name string, value any) error {
	b, err := runner.Read(root, name)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, value)
}

func LoadCampaign(root string) (Campaign, error) {
	return loadCampaignAt(runner.VMRoot, root)
}

func loadCampaignAt(scope, root string) (Campaign, error) {
	var c Campaign
	if err := privateRootAt(scope, root); err != nil {
		return c, err
	}
	if err := readJSON(root, "campaign.json", &c); err != nil {
		return c, err
	}
	if c.Schema != Schema || c.Root != root || c.Home != filepath.Join(scope, "home") || c.ID == "" || c.Store == "" || !providerVersionAllowed(c.Contract, c.CodexVersion) {
		return c, errors.New("incomplete or incompatible readiness campaign")
	}
	if c.CodexPath != filepath.Join(root, "bin/codex") || c.CWD != filepath.Join(root, "work") || privateRootAt(scope, c.Backup) != nil || c.CodexTemplate != "live-"+c.ID+"-codex" || c.ClaudeTemplate != "live-"+c.ID+"-claude" {
		return c, errors.New("campaign resource paths changed")
	}
	d, err := openDirectory(root)
	if err != nil {
		return c, err
	}
	err = privateDirectory(d)
	d.Close()
	if err != nil {
		return c, err
	}
	return c, c.Contract.Validate()
}

func storeIdentity(ctx context.Context, home string) (string, int, error) {
	db, err := runner.OpenReadOnly(filepath.Join(home, ".config/agent-director/state.db"))
	if err != nil {
		return "", 0, err
	}
	defer db.Close()
	var id string
	var schema int
	if err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&schema); err == nil {
		err = db.QueryRowContext(ctx, "SELECT value FROM store_meta WHERE key='store_id'").Scan(&id)
	}
	return id, schema, err
}

// Setup installs only explicit, hash-identified candidate/native payloads. The
// operator supplies the native Codex executable under VMRoot; no npm wrapper,
// account copy, system executable replacement or automatic download is used.
func Setup(ctx context.Context, r *runner.Run, o Options) (c Campaign, err error) {
	if err = privateRootAt(o.scopeRoot(), o.Root); err != nil {
		return c, err
	}
	if err = os.Mkdir(o.Root, 0700); err != nil {
		return c, err
	}
	lock, err := lockCampaignAt(o.scopeRoot(), o.Root)
	if err != nil {
		return c, err
	}
	defer lock.Close()
	c = Campaign{Schema: Schema, ID: uuid.NewString(), Home: r.Home, Root: o.Root, Backup: o.Backup, CWD: filepath.Join(o.Root, "work"), Templates: map[string]string{}}
	c.CodexHome = os.Getenv("CODEX_HOME")
	if c.CodexHome == "" {
		c.CodexHome = filepath.Join(r.Home, ".codex")
	}
	if !filepath.IsAbs(c.CodexHome) || filepath.Clean(c.CodexHome) != c.CodexHome {
		return c, errors.New("signed-in Codex home must be absolute")
	}
	defer func() {
		if err != nil && c.ConfigOverlay != "" {
			err = errors.Join(err, restoreConfig(c))
		}
	}()
	if err = r.Preflight(ctx); err != nil {
		return c, err
	}
	c.ClaudeVersion = r.Manifest.ProviderVersion
	if c.Kit, err = r.VerifyCandidate(ctx, false); err != nil {
		return c, err
	}
	if c.Contract, err = LoadProfile(r.Kit); err != nil {
		return c, err
	}
	if err = c.Contract.validateKitInputs(c.Kit); err != nil {
		return c, err
	}
	if err = readJSON(r.Kit, "qualification/source.json", &c.Product); err != nil {
		return c, err
	}
	digest, err := qualification.ProductDigest(c.Product)
	if err != nil || digest != c.Product.Product {
		return c, errors.New("candidate product provenance mismatch")
	}
	if err = r.InstallWithOptions(ctx, o.Backup, runner.InstallOptions{Maintenance: o.Maintenance, FreshStore: true, NoRecorder: true}); err != nil {
		return c, err
	}
	if err = os.Mkdir(filepath.Join(o.Root, "bin"), 0700); err != nil {
		return c, err
	}
	c.CodexPath = filepath.Join(o.Root, "bin/codex")
	if err = installCodexAt(o.scopeRoot(), o.CodexSource, c.CodexPath, o.CodexSHA256); err != nil {
		return c, err
	}
	c.CodexSHA256 = o.CodexSHA256
	_, version, err := r.Commands.Run(ctx, "codex-version", 15*time.Second, c.CodexPath, "--version")
	if err != nil {
		return c, err
	}
	c.CodexVersion = strings.TrimSpace(string(version))
	if c.CodexVersion == "" {
		return c, errors.New("selected binary returned no provider version")
	}
	if err = r.CodexSubscription(ctx, c.CodexPath); err != nil {
		return c, err
	}
	if err = overlayConfig(&c); err != nil {
		return c, err
	}
	if _, _, err = r.AD(ctx, "create-fresh-store", "list", "--limit", "1"); err != nil {
		return c, err
	}
	if c.Store, c.StoreSchema, err = storeIdentity(ctx, r.Home); err != nil {
		return c, err
	}
	if err = os.Mkdir(c.CWD, 0700); err != nil {
		return c, err
	}
	c.CodexTemplate, c.ClaudeTemplate = "live-"+c.ID+"-codex", "live-"+c.ID+"-claude"
	for _, item := range []struct {
		name, agent string
		args        []string
	}{
		{c.CodexTemplate, "codex", []string{"--model", "gpt-6.1-sol", "-c", "model_reasoning_effort=\"low\"", "--sandbox", "read-only", "--ask-for-approval", "never"}},
		{c.ClaudeTemplate, "claude", []string{"--model", "claude-sonnet-5-5", "--effort", "low"}},
	} {
		if err = r.MakeAgentTemplate(ctx, item.name, item.agent, c.CWD, item.args); err != nil {
			return c, err
		}
		b, e := runner.Read(filepath.Join(r.Home, ".config/agent-director/templates"), item.name+".toml")
		if e != nil {
			return c, e
		}
		c.Templates[item.name] = runner.Digest(b)
	}
	if err = writeJSON(filepath.Join(o.Root, "counts.json"), Counts{Schema: Schema, Campaign: c.ID}); err != nil {
		return c, err
	}
	if err = writeJSON(filepath.Join(o.Root, "zero-attempts.json"), zeroAttemptCount{Schema: Schema, Campaign: c.ID}); err != nil {
		return c, err
	}
	err = writeJSON(filepath.Join(o.Root, "campaign.json"), c)
	return c, err
}

func installCodexAt(scope, source, destination, expected string) error {
	rel, err := filepath.Rel(scope, source)
	if err != nil || len(expected) != 64 {
		return errors.New("native Codex source and SHA256 required")
	}
	if _, err = runner.Confined(scope, rel); err != nil {
		return err
	}
	fd, err := unix.Open(source, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), source)
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > 512<<20 {
		return errors.New("Codex payload must be a bounded native executable")
	}
	image, err := elf.NewFile(f)
	if err != nil {
		return errors.New("Codex payload is not a native ELF executable")
	}
	want := elf.EM_X86_64
	if runtime.GOARCH == "arm64" {
		want = elf.EM_AARCH64
	} else if runtime.GOARCH != "amd64" {
		return errors.New("unsupported native Codex platform")
	}
	if image.Machine != want || image.Class != elf.ELFCLASS64 {
		return errors.New("Codex payload platform mismatch")
	}
	target, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, e := io.Copy(io.MultiWriter(target, h), io.LimitReader(f, (512<<20)+1))
	if err = errors.Join(e, target.Sync(), target.Close()); err != nil {
		return err
	}
	if n != st.Size() || hex.EncodeToString(h.Sum(nil)) != expected {
		return errors.New("Codex native payload checksum mismatch")
	}
	return nil
}

func overlayConfig(c *Campaign) error {
	path := filepath.Join(c.Home, ".config/agent-director/config.toml")
	b, err := runner.Read(filepath.Dir(path), filepath.Base(path))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	c.ConfigAbsentBefore = os.IsNotExist(err)
	cfg := map[string]any{}
	if _, err = toml.Decode(string(b), &cfg); err != nil {
		return err
	}
	launch, ok := cfg["launch"].(map[string]any)
	if !ok {
		if cfg["launch"] != nil {
			return errors.New("invalid launch config table")
		}
		launch = map[string]any{}
		cfg["launch"] = launch
	}
	launch["codex_path"] = c.CodexPath
	var out bytes.Buffer
	if err = toml.NewEncoder(&out).Encode(cfg); err != nil {
		return err
	}
	// A fresh install has no config file; cleanup must restore that absence
	// rather than leave an empty replacement or invent a backup.
	if !c.ConfigAbsentBefore {
		if err = writeExclusive(filepath.Join(c.Backup, "config-before-codex.toml"), b, 0600); err != nil {
			return err
		}
		c.ConfigBefore = runner.Digest(b)
	}
	c.ConfigOverlay = runner.Digest(out.Bytes())
	return atomicReplace(path, out.Bytes())
}

func restoreConfig(c Campaign) error {
	path := filepath.Join(c.Home, ".config/agent-director/config.toml")
	now, err := runner.Read(filepath.Dir(path), filepath.Base(path))
	if c.ConfigAbsentBefore {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if runner.Digest(now) != c.ConfigOverlay {
			return errors.New("configuration changed during run; operator inspection required; no removal")
		}
		return os.Remove(path)
	}
	if err != nil {
		return err
	}
	before, err := runner.Read(c.Backup, "config-before-codex.toml")
	if err != nil {
		return err
	}
	if runner.Digest(before) != c.ConfigBefore {
		return errors.New("configuration backup changed; operator inspection required")
	}
	if runner.Digest(now) == c.ConfigBefore {
		return nil
	}
	if runner.Digest(now) != c.ConfigOverlay {
		return errors.New("configuration changed during run; no overwrite")
	}
	return atomicReplace(path, before)
}

func VerifyCampaign(ctx context.Context, r *runner.Run, c Campaign) error {
	return verifyCampaign(ctx, r, c, Options{})
}

func verifyCampaign(ctx context.Context, r *runner.Run, c Campaign, o Options) error {
	if c.Contract.ID != currentProfileID {
		return errors.New("retained contract profile is for evidence only; start a new campaign")
	}
	if o.testRoot == "" {
		if err := runner.ValidateHome(c.Home); err != nil {
			return err
		}
	} else if c.Home != o.expectedHome() || c.Home != r.Home {
		return errors.New("campaign HOME differs from the test root")
	}
	if _, err := os.Lstat(filepath.Join(c.Root, "closed.json")); err == nil {
		return errors.New("readiness campaign already closed")
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := r.Preflight(ctx); err != nil {
		return err
	}
	if r.Manifest.ProviderVersion != c.ClaudeVersion {
		return errors.New("Claude version changed")
	}
	k, err := r.VerifyCandidate(ctx, true)
	if err != nil {
		return err
	}
	if err := c.Contract.validateKitInputs(k); err != nil {
		return err
	}
	p, err := qualification.LoadProductSource(r.Kit, "qualification/source.json")
	if err != nil {
		return err
	}
	if err = qualification.VerifyProductKit(p, k); err != nil {
		return err
	}
	if p.Product != c.Product.Product || k.Version != c.Kit.Version || k.CommitStamp != c.Kit.CommitStamp {
		return errors.New("product source/version changed within campaign")
	}
	fd, err := unix.Open(c.CodexPath, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), c.CodexPath)
	st, statErr := f.Stat()
	if statErr != nil || !st.Mode().IsRegular() || st.Size() > 512<<20 {
		f.Close()
		return errors.New("selected Codex executable changed")
	}
	h := sha256.New()
	_, hashErr := io.Copy(h, io.LimitReader(f, (512<<20)+1))
	closeErr := f.Close()
	if errors.Join(hashErr, closeErr) != nil || hex.EncodeToString(h.Sum(nil)) != c.CodexSHA256 {
		return errors.New("selected Codex executable hash changed")
	}
	for name, hash := range c.Templates {
		b, err := runner.Read(filepath.Join(c.Home, ".config/agent-director/templates"), name+".toml")
		if err != nil || runner.Digest(b) != hash {
			return errors.New("run Template changed")
		}
	}
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(r.Home, ".codex")
	}
	if codexHome != c.CodexHome {
		return errors.New("signed-in Codex home changed")
	}
	_, v, err := r.Commands.Run(ctx, "codex-version", 10*time.Second, c.CodexPath, "--version")
	if err != nil || strings.TrimSpace(string(v)) != c.CodexVersion {
		return errors.New("Codex version gate failed")
	}
	if err = r.CodexSubscription(ctx, c.CodexPath); err != nil {
		return err
	}
	b, err := runner.Read(filepath.Join(c.Home, ".config/agent-director"), "config.toml")
	if err != nil {
		return err
	}
	if runner.Digest(b) != c.ConfigOverlay {
		return errors.New("run configuration changed")
	}
	id, schema, err := storeIdentity(ctx, c.Home)
	if err != nil || id != c.Store || schema != c.StoreSchema {
		return errors.New("run store changed")
	}
	return nil
}

func CleanupCampaign(c Campaign) error {
	for name, hash := range c.Templates {
		path := filepath.Join(c.Home, ".config/agent-director/templates", name+".toml")
		b, err := runner.Read(filepath.Dir(path), filepath.Base(path))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if runner.Digest(b) != hash {
			return fmt.Errorf("owned template %s changed; retained", name)
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	if err := restoreConfig(c); err != nil {
		return err
	}
	return writeJSON(filepath.Join(c.Root, "closed.json"), map[string]any{"campaign": c.ID, "closed": time.Now().UTC(), "store_restored": false})
}
