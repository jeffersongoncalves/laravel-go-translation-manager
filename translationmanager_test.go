package translationmanager_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"

	tm "github.com/jeffersongoncalves/laravel-go-translation-manager"
)

// newApp writes a fresh lang directory (plus a "billing" package namespace) and boots the app.
func newApp(t *testing.T) (*laraveltest.Client, string) {
	t.Helper()
	root := t.TempDir()
	lang := filepath.Join(root, "lang")
	files := map[string]string{
		"lang/en.json":                            `{"Welcome back": "Welcome back, :name"}`,
		"lang/pt_BR.json":                         `{"Welcome back": "Bem-vindo de volta, :name"}`,
		"lang/en/auth.json":                       `{"failed": "These credentials do not match.", "throttle": {"wait": "Wait :seconds seconds"}}`,
		"lang/pt_BR/auth.json":                    `{"failed": "Credenciais inválidas."}`,
		"lang/vendor/billing/pt_BR/invoices.json": `{"title": "Fatura (vendor)"}`,
		"billing/en/invoices.json":                `{"title": "Invoice"}`,
	}
	for path, body := range files {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	client := laraveltest.New(t, laravel.Options{
		Drivers: []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{tm.New(func(cfg *tm.Config) {
			cfg.Namespaces["billing"] = filepath.Join(root, "billing")
		})},
	}, laraveltest.Env(map[string]string{
		"DATABASE_URL":                  "sqlite::memory:",
		"TRANSLATION_MANAGER_LANG_PATH": lang,
	}), laraveltest.RefreshDatabase)
	return client, lang
}

func TestReadsFilesWithFallbackNamespacesAndPlaceholders(t *testing.T) {
	client, _ := newApp(t)
	ctx := client.Context()
	m := tm.From(ctx)

	if got := m.Locales(); !slices.Equal(got, []string{"en", "pt_BR"}) {
		t.Errorf("Locales = %v", got)
	}
	trans := func(locale, key string, replace map[string]string) string {
		t.Helper()
		line, err := m.Trans(ctx, locale, key, replace)
		if err != nil {
			t.Fatal(err)
		}
		return line
	}
	get := func(locale, key string) string {
		t.Helper()
		line, _, err := m.Get(ctx, locale, key)
		if err != nil {
			t.Fatal(err)
		}
		return line
	}
	cases := []struct{ got, want string }{
		{trans("pt_BR", "Welcome back", map[string]string{"name": "Ana"}), "Bem-vindo de volta, Ana"},
		{get("pt_BR", "auth.failed"), "Credenciais inválidas."},
		{trans("pt_BR", "auth.throttle.wait", map[string]string{"seconds": "5"}), "Wait 5 seconds"}, // falls back to en
		{get("en", "billing::invoices.title"), "Invoice"},
		{get("pt_BR", "billing::invoices.title"), "Fatura (vendor)"},
		{trans("en", "nope.missing", nil), "nope.missing"},
		{trans("en", "Welcome back", map[string]string{"name": "Bo", "names": "x"}), "Welcome back, Bo"},
	}
	for i, c := range cases {
		if c.got != c.want {
			t.Errorf("case %d = %q, want %q", i, c.got, c.want)
		}
	}
	if _, ok, _ := m.Get(ctx, "en", "nope.missing"); ok {
		t.Error("missing key found")
	}
}

func TestScanOverridesAndExport(t *testing.T) {
	client, lang := newApp(t)
	ctx := client.Context()
	m := tm.From(ctx)

	for range 2 { // a rescan updates in place
		if n, err := m.Scan(ctx); err != nil || n != 4 {
			t.Fatalf("Scan = %d, %v", n, err)
		}
	}
	if n, err := model.Query[tm.TranslationLine]().Count(ctx); err != nil || n != 4 {
		t.Fatalf("rows = %d, %v", n, err)
	}

	failed, err := model.Query[tm.TranslationLine]().WhereEq("group", "auth").WhereEq("key", "failed").First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if failed.FullKey() != "auth.failed" {
		t.Errorf("FullKey = %q", failed.FullKey())
	}
	if v, _ := failed.Value("pt_BR"); v != "Credenciais inválidas." {
		t.Errorf("Value = %q", v)
	}

	// Read once (cached), then override: the override wins right away.
	if line, _, _ := m.Get(ctx, "pt_BR", "auth.failed"); line != "Credenciais inválidas." {
		t.Errorf("before override = %q", line)
	}
	if err := failed.SetText(ctx, "pt_BR", "Login ou senha incorretos."); err != nil {
		t.Fatal(err)
	}
	if line, _, _ := m.Get(ctx, "pt_BR", "auth.failed"); line != "Login ou senha incorretos." {
		t.Errorf("after override = %q", line)
	}

	// A blank override is no override.
	if err := failed.SetText(ctx, "en", "  "); err != nil {
		t.Fatal(err)
	}
	if failed.Text == nil || len(failed.Text.V) != 1 {
		t.Errorf("Text = %+v", failed.Text)
	}

	missing, err := tm.Missing(ctx, "pt_BR")
	if err != nil || len(missing) != 1 || missing[0].FullKey() != "auth.throttle.wait" {
		t.Fatalf("Missing = %+v, %v", missing, err)
	}

	files, err := m.Export(ctx, nil, true)
	want := filepath.Join(lang, "pt_BR", "auth.json")
	if err != nil || !slices.Equal(files, []string{want}) {
		t.Fatalf("Export = %v, %v", files, err)
	}
	data, _ := os.ReadFile(want)
	var written map[string]any
	if err := json.Unmarshal(data, &written); err != nil || written["failed"] != "Login ou senha incorretos." {
		t.Errorf("written = %s, %v", data, err)
	}
	if n, err := model.Query[tm.TranslationLine]().WhereNotNull("text").Count(ctx); err != nil || n != 0 {
		t.Errorf("--clear left %d overrides, %v", n, err)
	}
	if line, _, _ := m.Get(ctx, "pt_BR", "auth.failed"); line != "Login ou senha incorretos." {
		t.Errorf("after export = %q", line)
	}
}
