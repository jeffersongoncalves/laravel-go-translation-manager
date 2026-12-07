![Laravel Go Translation Manager](banners/laravel-go-translation-manager.png)

# Laravel Go Translation Manager

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-translation-manager?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-translation-manager/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-translation-manager/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-translation-manager/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-translation-manager?style=flat-square)](LICENSE.md)

Database translation overrides on top of JSON lang files for [Laravel for Go](https://go.laravel.com).

Laravel for Go has no translator to hook into, so this package is the translator:

- it reads `lang/<locale>.json`, `lang/<locale>/<group>.json` and package namespaces;
- a non-empty override in the `translation_lines` table wins over the file, cached per group until a line of the group changes;
- `translation-manager:scan` copies every file line into the table, so an admin UI can list and edit them;
- `translation-manager:export` writes the overrides back into the files.

Go port of [jeffersongoncalves/laravel-translation-manager](https://github.com/jeffersongoncalves/laravel-translation-manager). Lang files are JSON (Go has no PHP arrays): `lang/en/auth.json` replaces `lang/en/auth.php`, nested objects become dotted keys (`auth.throttle.wait`).

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-translation-manager
```

```go
import tm "github.com/jeffersongoncalves/laravel-go-translation-manager"

laravel.Options{
	Packages: []laravel.Package{tm.New(func(cfg *tm.Config) {
		// billing::invoices.title reads <dir>/<locale>/invoices.json
		cfg.Namespaces["billing"] = "billing/lang"
	})},
}
```

Registering adds the `translation_lines` migration and both commands.

## Configuration

| Env | Default | Meaning |
|---|---|---|
| `TRANSLATION_MANAGER_LANG_PATH` | `lang` | The lang directory |
| `TRANSLATION_MANAGER_LOCALES` | — | Comma-separated locales; empty = every `<locale>/` and `<locale>.json` in the lang directory, plus the fallback |
| `APP_FALLBACK_LOCALE` | `en` | Used when the asked locale has no line |
| `TRANSLATION_MANAGER_CACHE_STORE` | default store | Cache store for the overrides |

`lang/vendor/<namespace>/<locale>/<group>.json` overrides a package namespace's own files, as in Laravel.

## Usage

```go
func show(r *web.Request) *web.Response {
	m := tm.From(r)
	line, err := m.Trans(r, "pt_BR", "Welcome back", map[string]string{"name": "Ana"}) // JSON key
	failed, ok, err := m.Get(r, "pt_BR", "auth.failed")                              // group.key
	title, ok, err := m.Get(r, "pt_BR", "billing::invoices.title")                   // namespace::group.key
	// ...
}
```

- `Get` tries the locale, then the fallback locale; `ok` is false when no file or override has the key.
- `Trans` replaces `:name` placeholders and returns the key itself when there's no line.
- Where PHP silently returns the file lines when the database or cache fails, Go returns the `error`.

Editing overrides (an admin UI):

```go
line, err := model.Query[tm.TranslationLine]().WhereEq("group", "auth").WhereEq("key", "failed").First(ctx)
line.Value("pt_BR")                                    // override, else file value
line.FullKey()                                         // "auth.failed"
err = line.SetText(ctx, "pt_BR", "Login ou senha incorretos.") // blank value removes the override
missing, err := tm.Missing(ctx, "pt_BR")               // lines with no value for pt_BR
```

Blank overrides are dropped on save, and every create, update or delete of a line flushes its group's cache.

## Commands

```bash
go run . translation-manager:scan
go run . translation-manager:export                       # every locale
go run . translation-manager:export --locale pt_BR --clear # only pt_BR, then drop the exported overrides
```

Lang files are read once per process: restart after editing them by hand (`export` refreshes the files it writes).

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
