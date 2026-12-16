package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"

	"hfsync/internal/hfcache"
	"hfsync/internal/hub"
)

var pid = os.Getpid()

// Service is the API the interface calls.
type Service struct {
	mu       sync.Mutex
	cfg      config
	standard string // the usual cache folder of this Mac
	dl       *hub.Downloader
	jobs     *queue
	trees    map[string][]hfcache.Want // by model@commit: never changes
	quit     bool
}

// Location is one of the two places models are kept.
type Location struct {
	Path   string `json:"path"` // "" when none is set
	Online bool   `json:"online"`
	Free   int64  `json:"free"` // including Clearable
	// Clearable is taken by things macOS removes by itself when space is needed.
	Clearable int64 `json:"clearable"`
	Total     int64 `json:"total"`
	Used      int64 `json:"used"` // by models, set by Library
}

// State describes the app's settings and disks.
type State struct {
	Local      Location `json:"local"`
	Backup     Location `json:"backup"`
	LocalAuto  bool     `json:"localAuto"`  // the standard cache folder
	BackupAuto bool     `json:"backupAuto"` // following the app's own disk
	Token      string   `json:"token"`      // "", "app" or "system"
	Theme      string   `json:"theme"`      // "light", "dark" or "" for the system's
	MaxSpeed   int64    `json:"maxSpeed"`   // of downloads, in bytes per second; 0 = no limit
	Retries    int      `json:"retries"`    // of a failed download; -1 = until it works
}

func NewService() (*Service, error) {
	standard, err := standardCache()
	if err != nil {
		return nil, err
	}
	dir, err := configDir()
	if err != nil {
		return nil, err
	}
	s := &Service{cfg: loadConfig(), standard: standard, trees: map[string][]hfcache.Want{}}
	s.dl = &hub.Downloader{Client: hub.New(s.token()), StateDir: filepath.Join(dir, "partial")}
	s.dl.Limit.Set(s.cfg.MaxSpeed)
	s.jobs = newQueue(func() {
		if app := application.Get(); app != nil {
			app.Event.Emit("changed", "")
		}
	})
	s.jobs.retries = s.retries
	return s, nil
}

// retries decides how often a download may be retried after an error.
func (s *Service) retries(err error) int {
	s.mu.Lock()
	n := s.cfg.Retries
	s.mu.Unlock()
	const damaged = 3 // each may write or transfer a whole big file again
	switch {
	case hub.Refused(err):
		return 0
	case (hfcache.IsCorrupt(err) || errors.Is(err, hub.ErrDamaged)) && (n < 0 || n > damaged):
		return damaged
	}
	return n
}

func (s *Service) token() string {
	if s.cfg.Token != "" {
		return s.cfg.Token
	}
	return systemToken()
}

func (s *Service) backupPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Backup != "" {
		return s.cfg.Backup
	}
	return appVolume()
}

func (s *Service) localPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Local != "" {
		return s.cfg.Local
	}
	return s.standard
}

// mounted reports whether the disk of a chosen folder is connected.
func (s *Service) mounted(path string) bool {
	s.mu.Lock()
	disk := s.cfg.Disks[path]
	s.mu.Unlock()
	return mounted(path, disk)
}

func (s *Service) location(path string) Location { return location(path, s.mounted(path)) }

// localRoot is this computer's cache, if it can be used right now: it may have been
// moved to a disk that isn't connected.
func (s *Service) localRoot() (hfcache.Root, error) {
	p := s.localPath()
	if !s.mounted(p) {
		return hfcache.Root{}, fmt.Errorf("the disk for the local cache %s is not connected", p)
	}
	return hfcache.Root{Path: p}, nil
}

// backupRoot is the backup location, if it can be used right now.
func (s *Service) backupRoot() (hfcache.Root, error) {
	p := s.backupPath()
	if p == "" {
		return hfcache.Root{}, errors.New("choose a backup location in Settings first")
	}
	if !s.mounted(p) {
		return hfcache.Root{}, fmt.Errorf("the disk for %s is not connected", p)
	}
	if sameDir(p, s.localPath()) {
		return hfcache.Root{}, errors.New("the backup location is the same as the local cache; change one in Settings")
	}
	return hfcache.Root{Path: p}, nil
}

// State returns settings and disk status.
func (s *Service) State() State {
	st := State{Local: s.location(s.localPath()), Backup: s.location(s.backupPath())}
	s.mu.Lock()
	defer s.mu.Unlock()
	st.LocalAuto, st.BackupAuto = s.cfg.Local == "", s.cfg.Backup == ""
	st.Theme, st.MaxSpeed, st.Retries = s.cfg.Theme, s.cfg.MaxSpeed, s.cfg.Retries
	if s.cfg.Token != "" {
		st.Token = "app"
	} else if systemToken() != "" {
		st.Token = "system"
	}
	return st
}

// ChooseFolder asks for a folder for the local cache or the backup. It returns
// "" if the user cancels.
func (s *Service) ChooseFolder(backup bool) (string, error) {
	title, start := "Local Cache", s.localPath()
	if backup {
		title, start = "Backup", s.backupPath()
	}
	if _, err := os.Stat(start); start == "" || err != nil {
		start = volumes()
	}
	return application.Get().Dialog.OpenFile().
		CanChooseDirectories(true).CanChooseFiles(false).CanCreateDirectories(true).ShowHiddenFiles(true).
		SetTitle(title).SetMessage("Models are kept in a “hub” folder inside the folder you choose.").
		SetButtonText("Use This Folder").SetDirectory(start).PromptForSingleSelection()
}

// SetFolder sets the local cache or the backup folder. "" restores the default:
// the standard Hugging Face cache, or the disk the app runs from. No models are
// moved.
func (s *Service) SetFolder(backup bool, path string) error {
	if s.jobs.unfinished() > 0 {
		return errors.New("finish or cancel the transfers under Activity before changing where models are kept")
	}
	other, fallback := s.backupPath(), s.standard
	if backup {
		other, fallback = s.localPath(), appVolume()
	}
	if path != "" {
		var err error
		if path, err = cleanFolder(path, other); err != nil {
			return err
		}
	} else if fallback != "" && other != "" && sameDir(fallback, other) {
		return errors.New("the local cache and the backup can't be the same folder")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if backup {
		s.cfg.Backup = path
	} else {
		s.cfg.Local = path
	}
	disks := map[string]string{}
	for _, p := range []string{s.cfg.Local, s.cfg.Backup} {
		if p == path && p != "" {
			disks[p] = diskOf(p)
		} else if d := s.cfg.Disks[p]; d != "" { // may not be connected now
			disks[p] = d
		}
		if disks[p] == "" {
			delete(disks, p)
		}
	}
	s.cfg.Disks = disks
	return s.cfg.save()
}

// SetTheme sets the app's look: "light", "dark", or "" to follow the system.
func (s *Service) SetTheme(theme string) error {
	if theme != "" && theme != "light" && theme != "dark" {
		return fmt.Errorf("unknown theme %q", theme)
	}
	applyTheme(theme)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Theme = theme
	return s.cfg.save()
}

// SetMaxSpeed limits downloads from Hugging Face, running ones too, to a number
// of bytes per second. 0 removes the limit.
func (s *Service) SetMaxSpeed(speed int64) error {
	if speed != 0 && speed < 100_000 {
		return errors.New("the maximum download speed must be at least 0.1 MB/s")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dl.Limit.Set(speed)
	s.cfg.MaxSpeed = speed
	return s.cfg.save()
}

// SetRetries sets how often a failed download starts again by itself: 0 for
// never, -1 for until it works.
func (s *Service) SetRetries(n int) error {
	if n < -1 {
		return errors.New("that's not a number of retries")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Retries = n
	return s.cfg.save()
}

// SetToken stores a Hugging Face access token for this app and returns the name
// of its account; "" removes it. A token that Hugging Face rejects isn't stored.
// If it can't be checked, such as offline, it is stored and the name is empty.
func (s *Service) SetToken(ctx context.Context, token string) (string, error) {
	token = strings.TrimSpace(token)
	user := ""
	if token != "" {
		var err error
		if user, err = hub.New(token).User(ctx); errors.Is(err, hub.ErrToken) {
			return "", err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Token = token
	s.dl.SetToken(s.token())
	return user, s.cfg.save()
}

// Presence says how much of a version a location holds.
type Presence struct {
	State string `json:"state"` // "none", "partial", "full", "differs"; "unfinished" has no usable file yet
	Size  int64  `json:"size"`
	// Interrupted: a download stopped halfway. Not set for versions in Library.
	Interrupted bool  `json:"interrupted"`
	Need        int64 `json:"need"` // bytes still to transfer; only set by Model
}

// Version is one usable version of a model, such as a quantization.
type Version struct {
	Key    string   `json:"key"`
	Label  string   `json:"label"`
	Format string   `json:"format"`
	Kind   string   `json:"kind"` // "model", "vision", "extra"
	Size   int64    `json:"size"`
	Files  []FileAt `json:"files"`
	Local  Presence `json:"local"`
	Backup Presence `json:"backup"`
}

// FileAt is a file and where it is present.
type FileAt struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Local  bool   `json:"local"`
	Backup bool   `json:"backup"`
}

// Cached is a model found in at least one location.
type Cached struct {
	ID       string    `json:"id"`
	Versions []Version `json:"versions"`
	Local    Presence  `json:"local"`
	Backup   Presence  `json:"backup"`
	// Interrupted: there is unfinished download data nobody is working on.
	// Busy: some program is downloading it right now.
	Interrupted bool `json:"interrupted"`
	Busy        bool `json:"busy"`
}

// Library is everything stored in both locations.
type Library struct {
	State  State    `json:"state"`
	Models []Cached `json:"models"`
}

func fileMap(r *hfcache.Repo) map[string]hfcache.File {
	m := map[string]hfcache.File{}
	if r != nil {
		for _, f := range r.Files {
			if !f.Broken {
				m[f.Path] = f
			}
		}
	}
	return m
}

func presence(v *Version, has func(FileAt) bool, absent, differs int) Presence {
	var p Presence
	n := 0
	for _, f := range v.Files {
		if has(f) {
			n++
			p.Size += f.Size
		}
	}
	switch {
	case n == 0:
		p.State = "none"
	case n < len(v.Files) || absent > 0:
		p.State = "partial"
	case differs > 0:
		p.State = "differs"
	default:
		p.State = "full"
	}
	return p
}

// versions groups files and marks where each is present. With a reference
// (the Hub's list) a file only counts if its content is the current one;
// otherwise the two copies are compared with each other.
func versions(files []hfcache.Want, local, backup map[string]hfcache.File, reference bool) []Version {
	entries := make([]hub.Entry, len(files))
	byPath := map[string]hfcache.Want{}
	for i, f := range files {
		entries[i] = hub.Entry{Path: f.Path, Size: f.Size}
		byPath[f.Path] = f
	}
	out := []Version{}
	for _, g := range hub.Group(entries) {
		v := Version{Key: g.Key, Label: g.Label, Format: g.Format, Kind: g.Kind, Size: g.Size}
		differs := 0
		for _, p := range g.Paths {
			w := byPath[p]
			l, inLocal := local[p]
			b, inBackup := backup[p]
			if reference {
				inLocal = inLocal && l.ETag == w.ETag
				inBackup = inBackup && b.ETag == w.ETag
			} else if inLocal && inBackup && (l.ETag != b.ETag || l.Size != b.Size) {
				differs++
			}
			v.Files = append(v.Files, FileAt{Path: p, Size: w.Size, Local: inLocal, Backup: inBackup})
		}
		v.Local = presence(&v, func(f FileAt) bool { return f.Local }, g.Absent, 0)
		v.Backup = presence(&v, func(f FileAt) bool { return f.Backup }, g.Absent, differs)
		out = append(out, v)
	}
	return out
}

// Library lists the models in both locations.
func (s *Service) Library() (*Library, error) {
	lib := &Library{State: s.State(), Models: []Cached{}}
	local := map[string]*hfcache.Repo{}
	backup := map[string]*hfcache.Repo{}
	load := func(r hfcache.Root, into map[string]*hfcache.Repo, used *int64) error {
		repos, total, err := r.Scan()
		if err != nil {
			return err
		}
		*used = total
		for i := range repos {
			into[repos[i].ID] = &repos[i]
		}
		return nil
	}
	if root, err := s.localRoot(); err == nil {
		if err := load(root, local, &lib.State.Local.Used); err != nil {
			return nil, fmt.Errorf("can't read the local cache: %w", err)
		}
	}
	if root, err := s.backupRoot(); err == nil {
		if err := load(root, backup, &lib.State.Backup.Used); err != nil {
			return nil, fmt.Errorf("can't read the backup location: %w", err)
		}
	}
	ids := map[string]bool{}
	for id := range local {
		ids[id] = true
	}
	for id := range backup {
		ids[id] = true
	}
	for id := range ids {
		l, b := fileMap(local[id]), fileMap(backup[id])
		var files []hfcache.Want
		for p, f := range l {
			files = append(files, hfcache.Want{Path: p, Size: f.Size, ETag: f.ETag})
		}
		for p, f := range b {
			if _, ok := l[p]; !ok {
				files = append(files, hfcache.Want{Path: p, Size: f.Size, ETag: f.ETag})
			}
		}
		sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
		m := Cached{ID: id, Versions: versions(files, l, b, false)}
		m.Local = overall(m.Versions, local[id], func(v Version) Presence { return v.Local })
		m.Backup = overall(m.Versions, backup[id], func(v Version) Presence { return v.Backup })
		for p, r := range map[*Presence]*hfcache.Repo{&m.Local: local[id], &m.Backup: backup[id]} {
			if r != nil {
				p.Interrupted = len(r.Unfinished) > 0
				m.Interrupted = m.Interrupted || p.Interrupted
				m.Busy = m.Busy || r.Busy
			}
		}
		lib.Models = append(lib.Models, m)
	}
	sort.Slice(lib.Models, func(i, j int) bool {
		return strings.ToLower(lib.Models[i].ID) < strings.ToLower(lib.Models[j].ID)
	})
	return lib, nil
}

func overall(vs []Version, r *hfcache.Repo, side func(Version) Presence) Presence {
	p := Presence{State: "none"}
	if r == nil {
		return p
	}
	p.Size = r.Size + r.Partial
	p.State = "full"
	any := false
	for _, v := range vs {
		switch st := side(v).State; st {
		case "none", "partial":
			p.State = "partial"
			any = any || st == "partial"
		case "differs":
			any = true
			if p.State == "full" {
				p.State = "differs"
			}
		default:
			any = true
		}
	}
	if !any {
		p.State = "unfinished"
	} else if r.Partial > 0 {
		p.State = "partial"
	}
	return p
}

// Result is a search hit.
type Result struct {
	ID        string   `json:"id"`
	Downloads int64    `json:"downloads"`
	Likes     int64    `json:"likes"`
	Task      string   `json:"task"`
	Formats   []string `json:"formats"`
	Modified  string   `json:"modified"`
	Gated     bool     `json:"gated"`
	Parent    string   `json:"parent"` // model this one was made from, if its publisher says so
}

// parentOf reads the base_model tags: "base_model:<id>" and, usually,
// "base_model:<relation>:<id>". Merges name several models; the first counts.
func parentOf(id string, tags []string) string {
	for _, t := range tags {
		base, ok := strings.CutPrefix(t, "base_model:")
		if !ok {
			continue
		}
		if i := strings.LastIndexByte(base, ':'); i >= 0 {
			base = base[i+1:]
		}
		if base != id && hfcache.ValidID(base) == nil {
			return base
		}
	}
	return ""
}

// Format is a model file format, by its tag on Hugging Face.
type Format struct {
	Tag  string `json:"tag"`
	Name string `json:"name"`
}

var formats = []Format{
	{"gguf", "GGUF"}, {"mlx", "MLX"}, {"safetensors", "Safetensors"}, {"pytorch", "PyTorch"}, {"onnx", "ONNX"},
	{"coreml", "Core ML"}, {"openvino", "OpenVINO"}, {"tensorrt", "TensorRT"}, {"litert", "LiteRT"}, {"tflite", "TFLite"},
	{"tf", "TensorFlow"}, {"jax", "JAX"}, {"nemo", "NeMo"},
}

// Formats lists the formats that can be searched for.
func (s *Service) Formats() []Format { return formats }

func result(m hub.Model) Result {
	r := Result{ID: m.ID, Downloads: m.Downloads, Likes: m.Likes, Task: strings.ReplaceAll(m.Task, "-", " "),
		Modified: m.Modified, Gated: bool(m.Gated), Formats: []string{}}
	r.Parent = parentOf(m.ID, m.Tags)
	for _, f := range formats {
		if slices.Contains(m.Tags, f.Tag) {
			r.Formats = append(r.Formats, f.Name)
		}
	}
	return r
}

func results(ms []hub.Model) []Result {
	out := []Result{}
	for _, m := range ms {
		out = append(out, result(m))
	}
	return out
}

// Search looks for models on Hugging Face that have any of the given formats and
// do any of the given tasks; an empty list doesn't narrow anything. A pasted model link works too.
func (s *Service) Search(ctx context.Context, query string, tags, tasks []string, sort string) ([]Result, error) {
	query = strings.TrimSpace(query)
	if rest, ok := strings.CutPrefix(query, "https://huggingface.co/"); ok {
		parts := strings.Split(strings.SplitN(rest, "?", 2)[0], "/")
		query = strings.Join(parts[:min(2, len(parts))], "/")
		tags, tasks = nil, nil
	}
	names := make([]string, len(tasks)) // the interface gets them with spaces
	for i, t := range tasks {
		names[i] = strings.ReplaceAll(t, " ", "-")
	}
	if len(tags) == len(formats) {
		tags = nil // everything: no need to filter
	}
	ms, err := s.dl.Search(ctx, query, tags, names, sort)
	return results(ms), err
}

// Related lists other repos with quantized versions of a model.
func (s *Service) Related(ctx context.Context, id string) ([]Result, error) {
	if err := hfcache.ValidID(id); err != nil {
		return nil, err
	}
	ms, err := s.dl.Quantized(ctx, id)
	return results(ms), err
}

// Detail is a model on Hugging Face with its available versions.
type Detail struct {
	Result
	Commit   string    `json:"commit"`
	Versions []Version `json:"versions"`
}

func (s *Service) tree(ctx context.Context, id, commit string) ([]hfcache.Want, error) {
	key := id + "@" + commit
	s.mu.Lock()
	t, ok := s.trees[key]
	s.mu.Unlock()
	if ok {
		return t, nil
	}
	t, err := s.dl.Tree(ctx, id, commit)
	if err == nil {
		s.mu.Lock()
		s.trees[key] = t
		s.mu.Unlock()
	}
	return t, err
}

// Model returns the versions a model offers and which are already stored.
func (s *Service) Model(ctx context.Context, id string) (*Detail, error) {
	if err := hfcache.ValidID(id); err != nil {
		return nil, err
	}
	info, err := s.dl.Info(ctx, id)
	if err != nil {
		return nil, err
	}
	info.ID = id
	files, err := s.tree(ctx, id, info.Commit)
	if err != nil {
		return nil, err
	}
	var local, backup *hfcache.Repo
	if root, err := s.localRoot(); err == nil {
		if local, err = root.ScanRepo(id); err != nil {
			return nil, err
		}
	}
	if root, err := s.backupRoot(); err == nil {
		backup, _ = root.ScanRepo(id)
	}
	d := &Detail{Result: result(info.Model), Commit: info.Commit,
		Versions: versions(files, fileMap(local), fileMap(backup), true)}
	byPath := map[string]hfcache.Want{}
	for _, w := range files {
		byPath[w.Path] = w
	}
	for i := range d.Versions {
		v := &d.Versions[i]
		wants := make([]hfcache.Want, len(v.Files))
		for k, f := range v.Files {
			wants[k] = byPath[f.Path]
		}
		look := func(p *Presence, root hfcache.Root, err error, r *hfcache.Repo) {
			if err != nil || r == nil {
				return
			}
			p.Need = root.Need(id, info.Commit, wants)
			open := root.Interrupted(r, id, info.Commit, files)
			p.Interrupted = slices.ContainsFunc(wants, func(w hfcache.Want) bool { return open[w.Path] })
		}
		root, err := s.localRoot()
		look(&v.Local, root, err, local)
		root, err = s.backupRoot()
		look(&v.Backup, root, err, backup)
	}
	return d, nil
}

// Download queues files of a model revision for download to the local cache or
// straight to the backup.
func (s *Service) Download(ctx context.Context, id, commit, label string, paths []string, toBackup bool) error {
	if err := hfcache.ValidID(id); err != nil {
		return err
	}
	tree, err := s.tree(ctx, id, commit)
	if err != nil {
		return err
	}
	all := map[string]string{}
	pick := map[string]bool{}
	for _, p := range paths {
		pick[p] = true
	}
	var wants []hfcache.Want
	var total int64
	for _, w := range tree {
		all[w.Path] = w.ETag
		if pick[w.Path] {
			wants = append(wants, w)
			total += w.Size
		}
	}
	if len(wants) == 0 || len(wants) != len(pick) {
		return errors.New("some of those files are not in this model any more; reload it and try again")
	}
	// Largest first, so an unfinished model isn't just a set of small files that
	// looks complete.
	sort.SliceStable(wants, func(i, j int) bool { return wants[i].Size > wants[j].Size })
	root, err := s.root(toBackup)
	if err != nil {
		return err
	}
	repo, err := root.ScanRepo(id)
	if err != nil {
		return err
	}
	before := fileMap(repo)
	missing := root.Missing(id, commit, wants)
	files := make([]JobFile, len(wants))
	for i, w := range wants {
		files[i] = JobFile{Path: w.Path, Size: w.Size, Done: w.Size}
		if slices.Contains(missing, w) {
			files[i].Done = s.dl.Saved(w, root.PartialPath(id, w.ETag))
		}
	}
	fetch := s.fetch(id, commit, !toBackup)
	s.jobs.add(&job{
		Job:   Job{Kind: "download", Backup: toBackup, Model: id, Label: label, Total: total},
		files: files,
		paths: sorted(paths),
		run: func(ctx context.Context, p hfcache.Progress) error {
			if !s.mounted(root.Path) {
				return errors.New("the disk is not connected")
			}
			return root.Download(ctx, id, commit, wants, all, fetch, p)
		},
		tidy: func() {
			etags := make([]string, len(wants))
			for i, w := range wants {
				etags[i] = w.ETag
				s.dl.Forget(root.PartialPath(id, w.ETag))
			}
			root.DiscardPartials(id, etags)
			// Also drop files this download finished, but none from before it.
			added := Item{ID: id}
			for _, w := range wants {
				if _, had := before[w.Path]; !had {
					added.Paths = append(added.Paths, w.Path)
				}
			}
			if added.Paths = presentPaths(root, added); len(added.Paths) > 0 {
				root.Delete(id, added.Paths)
			}
		},
	})
	return nil
}

// fetch gets files for one location: copied from the other one if that has the
// same content, otherwise downloaded.
func (s *Service) fetch(id, commit string, otherIsBackup bool) hfcache.FetchFunc {
	download := s.dl.Fetch(id, commit)
	return func(ctx context.Context, w hfcache.Want, partial string, p hfcache.Progress) error {
		if other, err := s.root(otherIsBackup); err == nil {
			if from := other.Holding(id, w); from != "" {
				s.dl.Forget(partial) // the copy replaces any unfinished download
				err := hfcache.CopyFile(ctx, from, partial, w, p)
				if err == nil || ctx.Err() != nil {
					return err
				}
				log.Printf("copying %s of %s failed, downloading it: %v", w.Path, id, err)
			}
		}
		return download(ctx, w, partial, p)
	}
}

// interrupted finds the versions an unfinished download in root belongs to.
func (s *Service) interrupted(ctx context.Context, root hfcache.Root, id string) (commit string, vs []Version, err error) {
	repo, err := root.ScanRepo(id)
	if err != nil {
		return "", nil, err
	}
	info, err := s.dl.Info(ctx, id)
	if err != nil {
		return "", nil, err
	}
	files, err := s.tree(ctx, id, info.Commit)
	if err != nil {
		return "", nil, err
	}
	open := root.Interrupted(repo, id, info.Commit, files)
	for _, v := range versions(files, fileMap(repo), nil, true) {
		if slices.ContainsFunc(v.Files, func(f FileAt) bool { return open[f.Path] }) {
			vs = append(vs, v)
		}
	}
	return info.Commit, vs, nil
}

func (v Version) paths() (out []string) {
	for _, f := range v.Files {
		out = append(out, f.Path)
	}
	return out
}

// ResumeInterrupted continues a model's interrupted downloads, including ones
// left from before the app was last quit.
func (s *Service) ResumeInterrupted(ctx context.Context, id string) error {
	if ids := s.jobs.stopped(id); len(ids) > 0 {
		for _, n := range ids {
			s.jobs.resume(n)
		}
		return nil
	}
	found := false
	for _, toBackup := range []bool{false, true} {
		root, err := s.root(toBackup)
		if err != nil {
			continue // not connected
		}
		commit, vs, err := s.interrupted(ctx, root, id)
		if err != nil {
			return err
		}
		for _, v := range vs {
			found = true
			if err := s.Download(ctx, id, commit, v.Label, v.paths(), toBackup); err != nil {
				return err
			}
		}
	}
	if !found {
		return errors.New("this model was updated since, so the old download can't be continued; delete it and download again")
	}
	return nil
}

// DeleteInterrupted removes what interrupted downloads of a model left behind.
// Versions that are complete stay.
func (s *Service) DeleteInterrupted(ctx context.Context, id string) error {
	if err := hfcache.ValidID(id); err != nil {
		return err
	}
	defer s.jobs.onDone()
	for _, n := range s.jobs.stopped(id) {
		s.jobs.cancelJob(n)
	}
	for _, inBackup := range []bool{false, true} {
		if root, err := s.root(inBackup); err == nil {
			if err := s.discard(ctx, root, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) discard(ctx context.Context, root hfcache.Root, id string) error {
	repo, err := root.ScanRepo(id)
	if err != nil || len(repo.Unfinished) == 0 {
		return err
	}
	// Without a connection only the unfinished files themselves are known.
	commit, vs, _ := s.interrupted(ctx, root, id)
	var paths []string
	for _, v := range vs {
		paths = append(paths, v.paths()...)
	}
	return s.jobs.whileIdle(id, func() error {
		if err := root.DiscardUnfinished(id, commit, paths); err != nil {
			return err
		}
		for _, etag := range repo.Unfinished {
			s.dl.Forget(root.PartialPath(id, etag))
		}
		return nil
	})
}

func sorted(p []string) []string {
	p = slices.Clone(p)
	slices.Sort(p)
	return p
}

// Item selects a model, or only some files of it when Paths is not empty.
type Item struct {
	ID    string   `json:"id"`
	Label string   `json:"label"`
	Paths []string `json:"paths"`
}

func (i Item) paths() []string {
	if len(i.Paths) == 0 {
		return nil
	}
	return i.Paths
}

// Copy queues copies from this Mac to the backup location, or back.
func (s *Service) Copy(items []Item, toBackup bool) error {
	backup, err := s.backupRoot()
	if err != nil {
		return err
	}
	local, err := s.localRoot()
	if err != nil {
		return err
	}
	src, dst, kind := local, backup, "backup"
	if !toBackup {
		src, dst, kind = backup, local, "restore"
	}
	for _, it := range items {
		repo, err := src.ScanRepo(it.ID)
		if err != nil {
			return err
		}
		have := fileMap(repo)
		paths := it.paths()
		if paths == nil {
			for p := range have { // damaged files are left out
				paths = append(paths, p)
			}
		}
		var total int64
		var present []string
		for _, p := range paths {
			if f, ok := have[p]; ok { // a partly stored version copies what's there
				present = append(present, p)
				total += f.Size
			}
		}
		if len(present) == 0 {
			return fmt.Errorf("%s has nothing to copy there", it.ID)
		}
		id, present := it.ID, sorted(present)
		files := make([]JobFile, len(present))
		for i, p := range present {
			files[i] = JobFile{Path: p, Size: have[p].Size, State: "waiting"}
		}
		s.jobs.add(&job{
			Job:   Job{Kind: kind, Backup: toBackup, Model: id, Label: it.Label, Total: total},
			files: files,
			paths: present,
			run: func(ctx context.Context, p hfcache.Progress) error {
				if !s.mounted(src.Path) || !s.mounted(dst.Path) {
					return errors.New("the disk is not connected")
				}
				return hfcache.Copy(ctx, src, dst, id, present, p)
			},
		})
	}
	return nil
}

func (s *Service) root(fromBackup bool) (hfcache.Root, error) {
	if fromBackup {
		return s.backupRoot()
	}
	return s.localRoot()
}

// DeleteSize returns the space deleting would really free: data that other
// models share stays, and isn't counted.
func (s *Service) DeleteSize(items []Item, fromBackup bool) (int64, error) {
	root, err := s.root(fromBackup)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, it := range items {
		n, err := root.DeleteSize(it.ID, presentPaths(root, it))
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// presentPaths limits a selection to files that exist in root.
func presentPaths(root hfcache.Root, it Item) []string {
	if len(it.Paths) == 0 {
		return nil
	}
	repo, err := root.ScanRepo(it.ID)
	if err != nil {
		return it.Paths
	}
	out := []string{}
	for _, f := range repo.Files {
		if slices.Contains(it.Paths, f.Path) {
			out = append(out, f.Path)
		}
	}
	return out
}

// Delete permanently removes models or versions from one location.
func (s *Service) Delete(items []Item, fromBackup bool) error {
	root, err := s.root(fromBackup)
	if err != nil {
		return err
	}
	defer s.jobs.onDone()
	for _, it := range items {
		err := s.jobs.whileIdle(it.ID, func() error { return root.Delete(it.ID, presentPaths(root, it)) })
		if err != nil {
			return fmt.Errorf("%s: %w", it.ID, err)
		}
	}
	return nil
}

// Jobs lists transfers.
func (s *Service) Jobs() []Job { return s.jobs.list() }

// JobFiles lists the files of a transfer and how far each one is.
func (s *Service) JobFiles(id int) []JobFile { return s.jobs.files(id) }

func (s *Service) Pause(id int)     { s.jobs.pause(id) }
func (s *Service) Resume(id int)    { s.jobs.resume(id) }
func (s *Service) CancelJob(id int) { s.jobs.cancelJob(id) }
func (s *Service) ClearFinished()   { s.jobs.clearFinished() }

// Reveal shows a model's folder in Finder or the file manager.
func (s *Service) Reveal(id string, inBackup bool) error {
	if err := hfcache.ValidID(id); err != nil {
		return err
	}
	root, err := s.root(inBackup)
	if err != nil {
		return err
	}
	return reveal(root.RepoDir(id))
}

// OpenPage opens a model's page on huggingface.co.
func (s *Service) OpenPage(id string) error {
	if err := hfcache.ValidID(id); err != nil {
		return err
	}
	return openURL("https://huggingface.co/" + id)
}

// confirmQuit asks before quitting interrupts transfers.
func (s *Service) confirmQuit() bool {
	s.mu.Lock()
	ok := s.quit
	s.mu.Unlock()
	if ok || s.jobs.activeCount() == 0 {
		return true
	}
	app := application.Get()
	d := app.Dialog.Question().SetTitle("Transfers are still running").
		SetMessage("Quitting stops them. Downloads continue where they left off when you start them again; copies restart with the current file.")
	stay := d.AddButton("Keep Running")
	quit := d.AddButton("Quit")
	quit.OnClick(func() {
		s.mu.Lock()
		s.quit = true
		s.mu.Unlock()
		app.Quit()
	})
	d.SetDefaultButton(stay)
	d.SetCancelButton(stay)
	d.Show()
	return false
}
