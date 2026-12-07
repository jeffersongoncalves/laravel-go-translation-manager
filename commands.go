package translationmanager

import (
	"context"
	"flag"
	"strings"

	"go.laravel.com/console"
)

// ScanCommand is translation-manager:scan.
type ScanCommand struct{}

func (*ScanCommand) Name() string { return "translation-manager:scan" }
func (*ScanCommand) Description() string {
	return "Read the app, JSON and package lang files into the translation_lines table"
}
func (*ScanCommand) Run(ctx context.Context, out *console.Console) error {
	m := From(ctx)
	count, err := m.Scan(ctx)
	if err != nil {
		return err
	}
	out.Successf("%d lines scanned for %s.", count, strings.Join(m.Locales(), ", "))
	return nil
}

// ExportCommand is translation-manager:export [--locale pt_BR ...] [--clear].
type ExportCommand struct {
	locales []string
	clear   bool
}

func (*ExportCommand) Name() string        { return "translation-manager:export" }
func (*ExportCommand) Description() string { return "Write the database overrides into the lang files" }
func (c *ExportCommand) Flags(flags *flag.FlagSet) {
	c.locales = nil
	flags.Func("locale", "Only this `locale` (repeat for more; default all)", func(v string) error {
		c.locales = append(c.locales, v)
		return nil
	})
	flags.BoolVar(&c.clear, "clear", false, "Remove the exported overrides from the database")
}
func (c *ExportCommand) Run(ctx context.Context, out *console.Console) error {
	files, err := From(ctx).Export(ctx, c.locales, c.clear)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		out.Info("No overrides to export.")
		return nil
	}
	out.Successf("%d files written:", len(files))
	for _, file := range files {
		out.Linef("  - %s", file)
	}
	return nil
}
