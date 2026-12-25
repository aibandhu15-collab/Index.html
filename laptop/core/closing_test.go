package core

import (
	"fmt"
	"testing"
	"time"
)

func TestToClose(t *testing.T) {
	open := []Window{
		{"Camera", "windowscamera"},
		{"Train times - YouTube - Google Chrome", "chrome"},
		{"ChatGPT - Google Chrome", "chrome"},
		{"camera prices.txt - Notepad", "notepad"},
		{"Downloads", "explorer"},
		{"Work", "explorer"},
		{"Budget - Excel", "excel"},
		{"Film.mp4 - VLC media player", "vlc"},
		{"Inbox - Gmail - Personal - Microsoft\u200b Edge", "msedge"},
		{"Calculator", "calculatorapp"},
		{"Zoom Meeting", "zoom"},
		{"Settings", "applicationframehost"},
	}
	for name, want := range map[string]string{
		"camera": "[0] false", "close the camera": "[0] false", "Camera app": "[0] false",
		"youtube": "[1] true", "you tube": "[1] true", "chat gpt": "[2] true", "chatgpt.com": "[2] true", "gmail": "[8] true",
		"chrome": "[1 2] false", "browser": "[1 2] false", "google chrome": "[1 2] false",
		"google":  "[] false", // not every Chrome window
		"notepad": "[3] false", "file manager": "[4 5] false", "downloads": "[4] false", "my documents": "[] false",
		"excel": "[6] false", "vlc": "[7] false", "media player": "[7] false", "calculator": "[9] false",
		"settings": "[11] false", "word": "[] false", "x": "[] false", "the": "[] false", "": "[] false", "paint": "[] false",
	} {
		p, tab := ToClose(name, open)
		if got := fmt.Sprint(p, tab); got != want {
			t.Errorf("%q: %s, want %s", name, got, want)
		}
	}
	// A minimised store app hides its program; the title still tells.
	if p, _ := ToClose("camera", []Window{{"Camera", "applicationframehost"}}); len(p) != 1 {
		t.Error("minimised camera not found")
	}
}

func TestCloseCommand(t *testing.T) {
	st, f, p := setup(t)
	s, _ := st.StartPairing(false, time.Now())
	p.pair(s)
	want(t, "close while locked", p.do("device", `{"action":"close","text":"camera"}`), 403)
	f.open = true
	want(t, "close", p.do("device", `{"action":"close","text":"camera"}`), 200)
	want(t, "close nothing", p.do("device", `{"action":"close"}`), 400)
	if len(f.calls) != 1 || f.calls[0] != "close camera" {
		t.Error(f.calls)
	}
}
