package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func briefFile(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "brief.tmpl")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// A misspelt name is refused at start instead of being parsed and never used.
func TestBriefTextRefusesAnUnknownName(t *testing.T) {
	_, err := loadBriefText(briefFile(t, `{{define "foter"}}x{{end}}`))
	if err == nil || !strings.Contains(err.Error(), `"foter"`) {
		t.Errorf("err = %v", err)
	}
}

// A non-empty define replaces the default; an empty or blank one keeps it, as the doc says, and {{""}} blanks it.
func TestBriefTextReplacesNonEmptyOnly(t *testing.T) {
	bt, err := loadBriefText(briefFile(t, `{{define "footer"}}the end {{.What}}{{end}}{{define "dismissed"}} {{end}}{{define "rownote"}}{{""}}{{end}}`))
	if err != nil {
		t.Fatal(err)
	}
	var footer, dismissed strings.Builder
	bt.ExecuteTemplate(&footer, "footer", map[string]string{"What": "all", "Generated": ""})
	bt.ExecuteTemplate(&dismissed, "dismissed", nil)
	if footer.String() != "the end all" {
		t.Errorf("footer %q", footer.String())
	}
	var rownote strings.Builder
	bt.ExecuteTemplate(&rownote, "rownote", map[string]string{"Row": ""})
	if rownote.String() != "" {
		t.Errorf(`{{""}} did not blank the rownote: %q`, rownote.String())
	}
	if !strings.Contains(dismissed.String(), "This panel was dismissed") {
		t.Errorf("an empty dismissed replaced the default: %q", dismissed.String())
	}
}
