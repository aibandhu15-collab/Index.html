package core

import (
	"regexp"
	"strings"
)

// everyday maps what people call things to what Windows can start.
var everyday = map[string]Target{}

func init() {
	for value, names := range map[string]string{
		"explorer":                  "file|file manager|files manager|file explorer|files|my files|my computer|this pc|windows explorer",
		"shell:Downloads":           "downloads|download folder|downloads folder",
		"shell:Personal":            "documents|my documents|documents folder",
		"shell:My Pictures":         "pictures|photos folder|pictures folder",
		"shell:Desktop":             "desktop|desktop folder",
		"shell:RecycleBinFolder":    "recycle bin|trash",
		"chrome":                    "google chrome|chrome browser|browser",
		"msedge":                    "edge|microsoft edge",
		"winword":                   "word|ms word|microsoft word",
		"excel":                     "ms excel|microsoft excel",
		"powerpnt":                  "powerpoint|power point|ms powerpoint|microsoft powerpoint",
		"calc":                      "calculator",
		"mspaint":                   "paint|ms paint",
		"notepad":                   "note pad",
		"taskmgr":                   "task manager",
		"control":                   "control panel",
		"cmd":                       "command prompt",
		"ms-settings:":              "settings|windows settings",
		"microsoft.windows.camera:": "camera",
		"ms-windows-store:":         "store|microsoft store",
	} {
		for _, n := range strings.Split(names, "|") {
			everyday[n] = Target{"app", value}
		}
	}
	for value, names := range map[string]string{
		"https://chatgpt.com":       "chatgpt|chat gpt",
		"https://gemini.google.com": "gemini|google gemini",
		"https://claude.ai":         "claude",
		"https://www.youtube.com":   "youtube|you tube",
		"https://mail.google.com":   "gmail",
		"https://www.google.com":    "google",
		"https://web.whatsapp.com":  "whatsapp|whatsapp web",
	} {
		for _, n := range strings.Split(names, "|") {
			everyday[n] = Target{"url", value}
		}
	}
}

var (
	openPrefix = regexp.MustCompile(`(?i)^(please )?(open|start|launch|run) +(the |my )?`)
	bareSite   = regexp.MustCompile(`(?i)^[\w-]+(\.[\w-]+)*\.(com|org|net|in|io|ai|dev|app|co|gov|edu)(/\S*)?$`)
)

// Resolve turns everyday wording ("open file manager") into something Windows
// can start. Anything it does not recognise is returned as typed.
func (t Target) Resolve() Target {
	if t.Kind != "app" {
		return t
	}
	for _, v := range []string{t.Value, openPrefix.ReplaceAllString(t.Value, "")} {
		if r, ok := everyday[strings.ToLower(strings.Join(strings.Fields(v), " "))]; ok {
			return r
		}
		if bareSite.MatchString(v) {
			return Target{"url", "https://" + v}
		}
	}
	// Strip "open" only from plain words: a file may really be called that.
	if !strings.ContainsAny(t.Value, `\/:.`) {
		t.Value = openPrefix.ReplaceAllString(t.Value, "")
	}
	return t
}
