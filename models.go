package translationmanager

import (
	"context"
	"maps"
	"strings"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/schema"
)

// TranslationLine is one translation key: its file values (Source) and its overrides (Text),
// per locale. Namespace and Group are "*" for the JSON files.
type TranslationLine struct {
	ID        int64           `json:"id"`
	Namespace string          `json:"namespace"`
	Group     string          `json:"group"`
	Key       string          `json:"key"`
	Source    *db.JSON[Texts] `json:"source"`
	Text      *db.JSON[Texts] `json:"text"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

func (TranslationLine) TableName() string { return "translation_lines" }

func (l *TranslationLine) texts() Texts {
	if l.Text == nil {
		return nil
	}
	return l.Text.V
}

// normalized drops blank overrides; no override at all is nil (NULL).
func normalized(texts Texts) *db.JSON[Texts] {
	clean := Texts{}
	for locale, value := range texts {
		if strings.TrimSpace(value) != "" {
			clean[locale] = value
		}
	}
	if len(clean) == 0 {
		return nil
	}
	json := db.NewJSON(clean)
	return &json
}

// Creating defaults the namespace, drops blank overrides and flushes the group's cache.
func (l *TranslationLine) Creating(ctx context.Context) error {
	if l.Namespace == "" {
		l.Namespace = "*"
	}
	l.Text = normalized(l.texts())
	return From(ctx).Flush(ctx, l.Namespace, l.Group)
}

// Updating drops blank overrides and flushes the group's cache.
func (l *TranslationLine) Updating(ctx context.Context, values db.Values) error {
	if value, ok := values["text"]; ok {
		var texts Texts
		switch v := value.(type) {
		case db.JSON[Texts]:
			texts = v.V
		case *db.JSON[Texts]:
			if v != nil {
				texts = v.V
			}
		case Texts:
			texts = v
		}
		if text := normalized(texts); text != nil {
			values["text"] = *text
		} else {
			values["text"] = nil
		}
	}
	return From(ctx).Flush(ctx, l.Namespace, l.Group)
}

// Deleting flushes the group's cache.
func (l *TranslationLine) Deleting(ctx context.Context) error {
	return From(ctx).Flush(ctx, l.Namespace, l.Group)
}

// Value returns the override for locale, else the file value.
func (l *TranslationLine) Value(locale string) (string, bool) {
	for _, texts := range []*db.JSON[Texts]{l.Text, l.Source} {
		if texts != nil {
			if value := texts.V[locale]; strings.TrimSpace(value) != "" {
				return value, true
			}
		}
	}
	return "", false
}

// FullKey returns billing::invoices.title, auth.failed or the JSON key itself.
func (l *TranslationLine) FullKey() string {
	key := l.Key
	if l.Group != "*" {
		key = l.Group + "." + key
	}
	if l.Namespace != "*" {
		key = l.Namespace + "::" + key
	}
	return key
}

// SetText sets (or, with a blank value, removes) the override for locale.
func (l *TranslationLine) SetText(ctx context.Context, locale, value string) error {
	texts := maps.Clone(l.texts())
	if texts == nil {
		texts = Texts{}
	}
	texts[locale] = value
	if err := model.Update(ctx, l, db.Values{"text": db.NewJSON(texts)}); err != nil {
		return err
	}
	// The hook flushed before the write; flush again so no reader cached the old row.
	return From(ctx).Flush(ctx, l.Namespace, l.Group)
}

// Missing returns the lines with neither an override nor a file value for locale.
func Missing(ctx context.Context, locale string) ([]TranslationLine, error) {
	// ponytail: filtered in Go, JSON path queries differ per database.
	lines, err := model.Query[TranslationLine]().Get(ctx)
	if err != nil {
		return nil, err
	}
	missing := []TranslationLine{}
	for _, line := range lines {
		if _, ok := line.Value(locale); !ok {
			missing = append(missing, line)
		}
	}
	return missing, nil
}

// Migrations creates translation_lines; Register adds it.
var Migrations = []db.Migration{{Name: "2026_12_06_000000_create_translation_lines_table", Run: createTable}}

func createTable(ctx context.Context) error {
	return schema.Create(ctx, "translation_lines", func(t *schema.Blueprint) {
		t.ID()
		t.String("namespace").Length(100).Default("*")
		t.String("group").Length(100)
		t.String("key").Length(MaxKeyLength)
		t.JSON("source").Nullable()
		t.JSON("text").Nullable()
		t.Timestamps()
		t.Unique("namespace", "group", "key")
	})
}
