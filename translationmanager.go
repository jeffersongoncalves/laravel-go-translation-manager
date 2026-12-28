// Package translationmanager keeps translation overrides in the database, on top of JSON
// lang files, for Laravel for Go.
//
// Laravel for Go has no translator to hook into, so the package is the translator: it reads
// lang/<locale>.json and lang/<locale>/<group>.json (plus package namespaces), and a
// non-empty override in the translation_lines table wins over the file. Scan copies the
// files into the table so an admin UI can list and edit every line, Export writes the
// overrides back into the files.
package translationmanager

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/db"
	"go.laravel.com/model"
)

// MaxKeyLength is the longest key the table holds.
const MaxKeyLength = 500

// overridesTTL bounds the cached overrides; a change to a line flushes them sooner.
const overridesTTL = 30 * 24 * time.Hour

// Texts is locale → value.
type Texts = map[string]string

// Lines is locale → key → value.
type Lines = map[string]map[string]string

// Config holds the package settings.
type Config struct {
	LangPath string   // TRANSLATION_MANAGER_LANG_PATH, default "lang"
	Locales  []string // TRANSLATION_MANAGER_LOCALES (comma separated); empty = the locales found in LangPath
	// APP_FALLBACK_LOCALE, default "en": used when the asked locale has no line.
	FallbackLocale string
	Store          string // TRANSLATION_MANAGER_CACHE_STORE; "" = the default store
	// Package namespaces (billing::invoices.title) → their lang directory. Directories under
	// lang/vendor/<namespace> are namespaces too, and override the package's files.
	Namespaces map[string]string
}

// DefaultConfig is the config without env vars.
func DefaultConfig() Config {
	return Config{LangPath: "lang", FallbackLocale: "en", Namespaces: map[string]string{}}
}

// Manager is the package: register it, then resolve it with From.
type Manager struct {
	configure []func(cfg *Config)
	config    Config

	mu    sync.RWMutex
	files map[string]map[string]string // ponytail: lang files read once per process; restart (or Export) after editing them by hand
}

// New returns the package. configure runs after the env vars.
func New(configure ...func(cfg *Config)) *Manager {
	m := &Manager{configure: configure}
	m.config = m.build(nil)
	return m
}

// WithConfig returns a manager with cfg as is, for use outside the framework's Register.
func WithConfig(cfg Config) *Manager {
	return &Manager{config: cfg, files: map[string]map[string]string{}}
}

func (m *Manager) build(env interface {
	String(name string, fallback ...string) string
	List(name string) []string
}) Config {
	cfg := DefaultConfig()
	if env != nil {
		cfg.LangPath = env.String("TRANSLATION_MANAGER_LANG_PATH", cfg.LangPath)
		cfg.Locales = env.List("TRANSLATION_MANAGER_LOCALES")
		cfg.FallbackLocale = env.String("APP_FALLBACK_LOCALE", cfg.FallbackLocale)
		cfg.Store = env.String("TRANSLATION_MANAGER_CACHE_STORE", "")
	}
	for _, c := range m.configure {
		c(&cfg)
	}
	m.mu.Lock()
	m.files = map[string]map[string]string{}
	m.mu.Unlock()
	return cfg
}

// Register reads TRANSLATION_MANAGER_*, adds the migration and the two commands.
func (m *Manager) Register(app *laravel.Registrar) error {
	m.config = m.build(app.Env())
	app.Services(m)
	app.Migrations(Migrations...)
	app.Commands(&ScanCommand{}, &ExportCommand{})
	return nil
}

// From resolves the registered manager.
func From(ctx context.Context) *Manager { return laravel.ServicesOf[*Manager](ctx) }

// Config returns the resolved config.
func (m *Manager) Config() Config { return m.config }

func (m *Manager) cache(ctx context.Context) *cache.Cache {
	if m.config.Store != "" {
		return cache.Use(m.config.Store)
	}
	return cache.From(ctx)
}

func cacheKey(namespace, group string) string {
	return "translation-manager:" + namespace + ":" + group
}

// Flush forgets the cached overrides of a group.
func (m *Manager) Flush(ctx context.Context, namespace, group string) error {
	return m.cache(ctx).Forget(ctx, cacheKey(namespace, group))
}

// Overrides returns the database overrides of a group, cached until a line of the group changes.
func (m *Manager) Overrides(ctx context.Context, namespace, group string) (Lines, error) {
	return m.cache(ctx).Remember[Lines](ctx, cacheKey(namespace, group), overridesTTL, func(ctx context.Context) (Lines, error) {
		rows, err := model.Query[TranslationLine]().WhereEq("namespace", namespace).WhereEq("group", group).
			WhereNotNull("text").Get(ctx)
		if err != nil {
			return nil, err
		}
		lines := Lines{}
		for _, row := range rows {
			for locale, value := range row.texts() {
				if strings.TrimSpace(value) == "" {
					continue
				}
				if lines[locale] == nil {
					lines[locale] = map[string]string{}
				}
				lines[locale][row.Key] = value
			}
		}
		return lines, nil
	})
}

// readFile reads a JSON lang file, nested objects flattened to dotted keys when flatten.
// Missing or invalid = empty.
func readFile(path string, flatten bool) map[string]string {
	lines := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return lines
	}
	var object map[string]any
	if json.Unmarshal(data, &object) != nil {
		return lines
	}
	collect(object, "", flatten, lines)
	return lines
}

func collect(object map[string]any, prefix string, flatten bool, out map[string]string) {
	for key, value := range object {
		switch v := value.(type) {
		case string:
			out[prefix+key] = v
		case map[string]any:
			if flatten {
				collect(v, prefix+key+".", flatten, out)
			}
		}
	}
}

func (m *Manager) cachedFile(path string, flatten bool) map[string]string {
	m.mu.RLock()
	lines, ok := m.files[path]
	m.mu.RUnlock()
	if ok {
		return lines
	}
	lines = readFile(path, flatten)
	m.mu.Lock()
	m.files[path] = lines
	m.mu.Unlock()
	return lines
}

type langFile struct {
	path    string
	flatten bool
}

// filesOf returns the files of a group for locale, in load order (later wins).
func (m *Manager) filesOf(namespace, group, locale string) []langFile {
	lang := m.config.LangPath
	switch {
	case namespace == "*" && group == "*":
		return []langFile{{filepath.Join(lang, locale+".json"), false}}
	case namespace == "*":
		return []langFile{{filepath.Join(lang, locale, group+".json"), true}}
	}
	var files []langFile
	if hint, ok := m.config.Namespaces[namespace]; ok {
		files = append(files, langFile{filepath.Join(hint, locale, group+".json"), true})
	}
	return append(files, langFile{filepath.Join(lang, "vendor", namespace, locale, group+".json"), true})
}

func (m *Manager) fileLines(namespace, group, locale string, fresh bool) map[string]string {
	lines := map[string]string{}
	for _, f := range m.filesOf(namespace, group, locale) {
		if fresh {
			maps.Copy(lines, readFile(f.path, f.flatten))
		} else {
			maps.Copy(lines, m.cachedFile(f.path, f.flatten))
		}
	}
	return lines
}

func (m *Manager) lookup(ctx context.Context, locale, namespace, group, key string) (string, bool, error) {
	overrides, err := m.Overrides(ctx, namespace, group)
	if err != nil {
		return "", false, err
	}
	if value, ok := overrides[locale][key]; ok {
		return value, true, nil
	}
	value, ok := m.fileLines(namespace, group, locale, false)[key]
	return value, ok, nil
}

// Get returns the line for key in locale, else in the fallback locale. key is a JSON key
// ("Welcome back"), group.key (auth.failed) or namespace::group.key. ok is false when
// there's no line.
func (m *Manager) Get(ctx context.Context, locale, key string) (line string, ok bool, err error) {
	namespace, rest, found := strings.Cut(key, "::")
	if !found {
		namespace, rest = "*", key
	}
	locales := []string{locale}
	if m.config.FallbackLocale != locale {
		locales = append(locales, m.config.FallbackLocale)
	}
	for _, locale := range locales {
		if namespace == "*" {
			if line, ok, err = m.lookup(ctx, locale, "*", "*", rest); err != nil || ok {
				return line, ok, err
			}
		}
		if group, item, found := strings.Cut(rest, "."); found {
			if line, ok, err = m.lookup(ctx, locale, namespace, group, item); err != nil || ok {
				return line, ok, err
			}
		}
	}
	return "", false, nil
}

// Trans is Get with :name placeholders replaced; the key itself when there's no line.
func (m *Manager) Trans(ctx context.Context, locale, key string, replace map[string]string) (string, error) {
	line, ok, err := m.Get(ctx, locale, key)
	if err != nil {
		return "", err
	}
	if !ok {
		line = key
	}
	// Longest names first, so :name doesn't eat :names.
	names := slices.SortedFunc(maps.Keys(replace), func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	pairs := make([]string, 0, 2*len(names))
	for _, name := range names {
		pairs = append(pairs, ":"+name, replace[name])
	}
	return strings.NewReplacer(pairs...).Replace(line), nil
}

// Locales returns the configured locales, else the fallback locale plus every locale
// directory and <locale>.json in LangPath, sorted.
func (m *Manager) Locales() []string {
	if len(m.config.Locales) > 0 {
		return slices.Clone(m.config.Locales)
	}
	found := map[string]bool{m.config.FallbackLocale: true}
	entries, _ := os.ReadDir(m.config.LangPath)
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case entry.IsDir() && name != "vendor":
			found[name] = true
		case !entry.IsDir() && filepath.Ext(name) == ".json":
			found[strings.TrimSuffix(name, ".json")] = true
		}
	}
	delete(found, "")
	return slices.Sorted(maps.Keys(found))
}

// groupsIn returns the group names (auth, admin/users) of the JSON files under <root>/<locale>/.
func groupsIn(root string) []string {
	var groups []string
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "vendor" {
			continue
		}
		base := filepath.Join(root, entry.Name())
		_ = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && filepath.Ext(path) == ".json" {
				if rel, err := filepath.Rel(base, strings.TrimSuffix(path, ".json")); err == nil {
					groups = append(groups, filepath.ToSlash(rel))
				}
			}
			return nil
		})
	}
	return groups
}

type groupID struct{ namespace, group string }

func (m *Manager) groups() []groupID {
	seen := map[groupID]bool{{"*", "*"}: true}
	for _, group := range groupsIn(m.config.LangPath) {
		seen[groupID{"*", group}] = true
	}
	roots := map[string][]string{}
	for namespace, hint := range m.config.Namespaces {
		roots[namespace] = append(roots[namespace], hint)
	}
	vendor := filepath.Join(m.config.LangPath, "vendor")
	entries, _ := os.ReadDir(vendor)
	for _, entry := range entries {
		if entry.IsDir() {
			roots[entry.Name()] = append(roots[entry.Name()], filepath.Join(vendor, entry.Name()))
		}
	}
	for namespace, dirs := range roots {
		for _, dir := range dirs {
			for _, group := range groupsIn(dir) {
				seen[groupID{namespace, group}] = true
			}
		}
	}
	return slices.SortedFunc(maps.Keys(seen), func(a, b groupID) int {
		return cmp.Or(cmp.Compare(a.namespace, b.namespace), cmp.Compare(a.group, b.group))
	})
}

type lineID struct{ namespace, group, key string }

// Scan copies every lang file line into translation_lines (source), keeping the overrides.
// It returns how many lines there are.
func (m *Manager) Scan(ctx context.Context) (int, error) {
	locales := m.Locales()
	found := map[lineID]Texts{}
	for _, g := range m.groups() {
		for _, locale := range locales {
			for key, value := range m.fileLines(g.namespace, g.group, locale, true) {
				if utf8.RuneCountInString(key) > MaxKeyLength {
					continue
				}
				id := lineID{g.namespace, g.group, key}
				if found[id] == nil {
					found[id] = Texts{}
				}
				found[id][locale] = value
			}
		}
	}

	// ponytail: loads the table once and writes row by row; batch upserts if scans get slow.
	rows, err := model.Query[TranslationLine]().Get(ctx)
	if err != nil {
		return 0, err
	}
	existing := make(map[lineID]TranslationLine, len(rows))
	for _, row := range rows {
		existing[lineID{row.Namespace, row.Group, row.Key}] = row
	}
	for id, texts := range found {
		line, ok := existing[id]
		if !ok {
			source := db.NewJSON(texts)
			if err := model.Create(ctx, &TranslationLine{Namespace: id.namespace, Group: id.group, Key: id.key, Source: &source}); err != nil {
				return 0, err
			}
			continue
		}
		if line.Source == nil || !maps.Equal(line.Source.V, texts) {
			if err := model.Update(ctx, &line, db.Values{"source": db.NewJSON(texts)}); err != nil {
				return 0, err
			}
		}
	}
	return len(found), nil
}

// Export writes the overrides into the lang files (only locales, or all when empty) and
// returns the files written. clear then removes the exported overrides from the table.
func (m *Manager) Export(ctx context.Context, locales []string, clear bool) ([]string, error) {
	lines, err := model.Query[TranslationLine]().WhereNotNull("text").Get(ctx)
	if err != nil {
		return nil, err
	}
	type fileID struct{ namespace, group, locale string }
	byFile := map[fileID]map[string]string{}
	for _, line := range lines {
		for locale, value := range line.texts() {
			if strings.TrimSpace(value) == "" || (len(locales) > 0 && !slices.Contains(locales, locale)) {
				continue
			}
			id := fileID{line.Namespace, line.Group, locale}
			if byFile[id] == nil {
				byFile[id] = map[string]string{}
			}
			byFile[id][line.Key] = value
		}
	}

	ids := slices.SortedFunc(maps.Keys(byFile), func(a, b fileID) int {
		return cmp.Or(cmp.Compare(a.namespace, b.namespace), cmp.Compare(a.group, b.group), cmp.Compare(a.locale, b.locale))
	})
	written := []string{}
	for _, id := range ids {
		files := m.filesOf(id.namespace, id.group, id.locale)
		path := files[len(files)-1].path
		if err := writeFile(path, byFile[id], id.group != "*"); err != nil {
			return written, err
		}
		m.mu.Lock()
		delete(m.files, path)
		m.mu.Unlock()
		written = append(written, path)
	}

	if clear {
		for _, line := range lines {
			kept := Texts{}
			for locale, value := range line.texts() {
				if len(locales) > 0 && !slices.Contains(locales, locale) {
					kept[locale] = value
				}
			}
			var text any
			if len(kept) > 0 {
				text = db.NewJSON(kept)
			}
			if err := model.Update(ctx, &line, db.Values{"text": text}); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

// writeFile merges values into the JSON file at path (dotted keys nested when nested).
func writeFile(path string, values map[string]string, nested bool) error {
	current := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &current)
		if current == nil {
			current = map[string]any{}
		}
	}
	for key, value := range values {
		if nested {
			setDotted(current, key, value)
		} else {
			current[key] = value
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "    ")
	if err := enc.Encode(current); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func setDotted(object map[string]any, key, value string) {
	head, rest, found := strings.Cut(key, ".")
	if !found {
		object[key] = value
		return
	}
	child, ok := object[head].(map[string]any)
	if !ok {
		child = map[string]any{}
		object[head] = child
	}
	setDotted(child, rest, value)
}
