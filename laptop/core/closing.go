package core

import (
	"regexp"
	"slices"
	"strings"
)

// Window is one open window on the laptop.
type Window struct {
	Title   string
	Program string // file name without .exe, in lower case
}

var (
	closePrefix = regexp.MustCompile(`(?i)^(please )?(close|exit|quit) +`)
	closeExtra  = regexp.MustCompile(`(?i)^(the|my) +| +(app|application|program|window|website|site|page|tab)$`)
	browsers    = map[string]string{"chrome": "google chrome", "msedge": "microsoft edge", "firefox": "mozilla firefox", "brave": "brave", "opera": "opera"}
	// Where the program that ends up running is not named like what starts it.
	runsAs = map[string][]string{
		"calc":                      {"calculatorapp", "calculator", "calc"},
		"control":                   {},
		"ms-settings:":              {"systemsettings"},
		"microsoft.windows.camera:": {"windowscamera"},
		"ms-windows-store:":         {"winstore.app"},
	}
)

// squash makes "You Tube", "YouTube" and Edge's invisible characters comparable.
func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\u00a0' || r >= '\u200b' && r <= '\u200f' {
			return -1
		}
		return r
	}, strings.ToLower(s))
}

// titleParts splits "Budget - Excel" into what is shown and the program's name.
func titleParts(title string) (shown, program string) {
	for _, dash := range []string{" - ", " – ", " — "} {
		if i := strings.LastIndex(title, dash); i >= 0 {
			return title[:i], title[i+len(dash):]
		}
	}
	return "", title
}

// mentions finds whole words, so "x" is not found in "Excel".
func mentions(text, name string) bool {
	word := func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127) }
	have, want := strings.FieldsFunc(strings.ToLower(text), word), strings.FieldsFunc(strings.ToLower(name), word)
	for i := 0; len(want) > 0 && i+len(want) <= len(have); i++ {
		if slices.Equal(have[i:i+len(want)], want) {
			return true
		}
	}
	return len(squash(name)) >= 5 && strings.Contains(squash(text), squash(name))
}

// ToClose picks the windows meant by a spoken name, given front to back. With
// tab set, it is one browser window of which only the visible tab was meant.
func ToClose(name string, open []Window) (pick []int, tab bool) {
	name = closePrefix.ReplaceAllString(strings.TrimSpace(name), "")
	for {
		n := strings.TrimSpace(closeExtra.ReplaceAllString(name, ""))
		if n == name {
			break
		}
		name = n
	}
	if name == "" {
		return nil, false
	}
	t := Target{"app", name}.Resolve()
	known := t.Value != name // an everyday name
	names := []string{name}
	folder := strings.HasPrefix(t.Value, "shell:")
	if t.Kind == "url" || folder {
		for n, e := range everyday {
			if e == t {
				names = append(names, n)
			}
		}
		if site, ok := strings.CutPrefix(t.Value, "https://"); ok && bareSite.MatchString(name) {
			names = append(names, strings.Split(strings.TrimPrefix(site, "www."), ".")[0])
		}
	}
	find := func(ok func(Window) bool) (r []int) {
		for i, w := range open {
			if ok(w) {
				r = append(r, i)
			}
		}
		return
	}

	programs := []string{squash(name)}
	if t.Kind == "app" {
		if as, ok := runsAs[t.Value]; ok {
			programs = append(programs, as...)
		} else {
			programs = append(programs, strings.TrimSuffix(strings.ToLower(t.Value), ".exe"))
		}
	}
	if pick = find(func(w Window) bool { return slices.Contains(programs, w.Program) }); pick != nil {
		return pick, false
	}
	pick = find(func(w Window) bool {
		if _, web := browsers[w.Program]; web {
			return false
		}
		_, p := titleParts(w.Title)
		return slices.ContainsFunc(names, func(n string) bool {
			return squash(p) == squash(n) || !known && w.Program != "explorer" && mentions(p, n)
		})
	})
	if pick != nil {
		return pick, false
	}
	pick = find(func(w Window) bool {
		b, web := browsers[w.Program]
		shown, p := titleParts(w.Title)
		if squash(p) != squash(b) {
			shown = w.Title
		}
		return web && !folder && slices.ContainsFunc(names, func(n string) bool { return mentions(shown, n) })
	})
	if pick != nil {
		return pick[:1], true
	}
	return nil, false
}
