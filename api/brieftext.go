package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"text/template"
)

// The words of an agent brief that belong to one owner's setup (how to reach a machine, where its logs are, the
// standing rules) come from a template file given with -brief. It may define any of these templates; the ones it
// leaves out keep the built-in default below (an extension may add more: extraBriefParts in api/hooks.go):
//
//	dismissed  the line a dismissed panel's brief starts its problem with
//	rownote    a line or more right under a row's heading: .Row (its ID); empty for most rows
//	log        the command that shows a unit's recent log: .Machine, .Unit
//	footer     the brief's end: .What (a row ID or "all"), .Generated (a time)
//
// The default is plain and names no machine. Any other name in the file is refused at start, so a misspelt one
// fails loudly. A define with an empty body ({{define "footer"}}{{end}}) keeps the default: text/template keeps a
// non-empty template over an empty one (whitespace alone counts as empty). To blank one out, define it as {{""}}.
const defaultBriefText = `{{define "dismissed"}}(This panel was dismissed; the board shows the row as GO until the problem changes.)
{{end}}{{define "rownote"}}{{end}}{{define "log"}}on {{.Machine}}: journalctl -u {{.Unit}} -n 50 --no-pager; journalctl --user -u {{.Unit}} -n 50 --no-pager{{end}}{{define "footer"}}
## Where to look

- Logs on Linux: journalctl -u <unit> (system) or journalctl --user -u <unit>.
- What each check reads: the cockpit's checks.yaml; what each machine pushes: its push.yaml.
- Confirm the fix the way the board sees it: GET /api/brief/{{.What}} on the board.

Generated {{.Generated}}.
{{end}}`

// briefText is the brief's template set; main replaces it with -brief's.
var briefText = mustBriefText("")

// briefNames are the templates a -brief file may define ("file" is the file itself).
var briefNames = map[string]bool{"dismissed": true, "rownote": true, "log": true, "footer": true, "file": true}

// loadBriefText parses the default, then the file at path (if any) over it, so each of the file's non-empty
// templates replaces the default's of that name. A file that defines any other name is refused.
func loadBriefText(path string) (*template.Template, error) {
	t := template.Must(template.New("brief").Option("missingkey=error").Parse(defaultBriefText))
	names := []string{"dismissed", "rownote", "log", "footer"}
	for _, name := range slices.Sorted(maps.Keys(extraBriefParts)) {
		p := extraBriefParts[name]
		if briefNames[name] || name == "brief" {
			return nil, fmt.Errorf("brief part %q: the core already has one by that name", name)
		}
		if _, err := t.New(name).Parse(p.Default); err != nil {
			return nil, fmt.Errorf("brief part %q: %v", name, err)
		}
		names = append(names, name)
	}
	if path == "" {
		return t, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	alone, err := template.New("file").Parse(string(b))
	if err != nil {
		return nil, err
	}
	for _, d := range alone.Templates() {
		if _, extra := extraBriefParts[d.Name()]; !briefNames[d.Name()] && !extra {
			return nil, fmt.Errorf("%s: defines %q; a brief template may define only %s", path, d.Name(), strings.Join(names, ", "))
		}
	}
	if _, err := t.New("file").Parse(string(b)); err != nil {
		return nil, err
	}
	// Each template runs once on sample data, so one that asks for a field it isn't given fails here, at start.
	sample := map[string]map[string]string{"dismissed": nil, "rownote": {"Row": ""},
		"log": {"Machine": "", "Unit": ""}, "footer": {"What": "", "Generated": ""}}
	for name, p := range extraBriefParts {
		sample[name] = p.Sample
	}
	for name, data := range sample {
		if err := t.ExecuteTemplate(io.Discard, name, data); err != nil {
			return nil, err
		}
	}
	return t, nil
}

func mustBriefText(path string) *template.Template {
	t, err := loadBriefText(path)
	if err != nil {
		panic(err)
	}
	return t
}

// briefPart runs one of briefText's templates. They are checked at start, so an error here is a template that
// asks for data it isn't given: it shows in the brief rather than failing it.
func briefPart(name string, data any) string {
	var s strings.Builder
	if err := briefText.ExecuteTemplate(&s, name, data); err != nil {
		return fmt.Sprintf("(brief template %s: %v)\n", name, err)
	}
	return s.String()
}
