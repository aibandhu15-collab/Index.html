package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

type screen struct {
	acts   []string
	closed bool
	block  bool
	fail   string
}

func (s *screen) Do(ctx context.Context, a Act) (ActResult, error) {
	if s.block {
		<-ctx.Done()
		return ActResult{}, ctx.Err()
	}
	s.acts = append(s.acts, a.Op+a.Text)
	if a.Op == s.fail {
		return ActResult{Error: "nope"}, nil
	}
	if a.Op == "screenshot" {
		return ActResult{JPEG: []byte("jpg")}, nil
	}
	return ActResult{}, nil
}
func (s *screen) Open(t Target) error { s.acts = append(s.acts, "open "+t.Value); return nil }
func (s *screen) Close()              { s.closed = true }

func use(id, name, toolset, input string) string {
	if toolset != "" {
		toolset = `"toolset_name":"` + toolset + `",`
	}
	return fmt.Sprintf(`{"type":"tool_use","id":%q,"name":%q,%s"input":%s}`, id, name, toolset, input)
}

// ai plays scripted replies and keeps the requests.
func ai(t *testing.T, sc *screen, replies ...string) (*Agent, *[]map[string]any) {
	var reqs []map[string]any
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var q map[string]any
		json.Unmarshal(b, &q)
		q["beta"], q["key"] = strings.Join(r.Header.Values("anthropic-beta"), ","), r.Header.Get("Authorization")
		reqs = append(reqs, q)
		w.Header().Set("Content-Type", "application/json")
		if len(reqs) > len(replies) {
			w.WriteHeader(400)
			io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low"}}`)
			return
		}
		c := replies[len(reqs)-1]
		stop := "end_turn"
		if strings.Contains(c, `"tool_use"`) {
			stop = "tool_use"
		}
		fmt.Fprintf(w, `{"id":"m%d","type":"message","role":"assistant","model":"claude-opus-5-6","stop_reason":%q,"content":[%s],"usage":{"input_tokens":1000,"output_tokens":100}}`, len(reqs), stop, c)
	}))
	t.Cleanup(h.Close)
	return &Agent{Key: func() (string, error) { return "k", nil }, Desktop: func() (Desktop, error) { return sc, nil }, Log: t.Logf,
		Options: []option.RequestOption{option.WithBaseURL(h.URL), option.WithMaxRetries(0)}}, &reqs
}

func until(t *testing.T, a *Agent, ok func(TaskState) bool) TaskState {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if s := a.State(); ok(s) {
			return s
		}
	}
	t.Fatalf("stuck: %+v", a.State())
	return TaskState{}
}
func ended(s TaskState) bool { return !s.Running }

func content(q map[string]any, msg int) []any {
	ms := q["messages"].([]any)
	if msg < 0 {
		msg += len(ms)
	}
	return ms[msg].(map[string]any)["content"].([]any)
}

func TestAgentTask(t *testing.T) {
	sc := &screen{}
	a, reqs := ai(t, sc,
		`{"type":"thinking","thinking":"Opening it","signature":"sig"},`+use("1", "open_on_laptop", "", `{"target":"open notepad"}`)+","+
			use("2", "type", "computer", `{"text":"hello"}`),
		use("3", "ask_user", "", `{"question":"Save it?","yes_no":true}`)+","+use("4", "key", "computer", `{"text":"ctrl+s"}`),
		`{"type":"text","text":"Done."}`, `{"type":"text","text":"Bold now."}`)
	if err := a.Start("write hello"); err != nil {
		t.Fatal(err)
	}
	if a.Start("another") == nil {
		t.Error("two tasks at once")
	}
	s := until(t, a, func(s TaskState) bool { return s.Question != "" })
	if s.Question != "Save it?" || !s.YesNo || strings.Contains(strings.Join(sc.acts, ","), "ctrl+s") {
		t.Fatal("acted before the answer", s, sc.acts)
	}
	if a.Answer(s.ID, "Older question?", "yes") == nil || a.Answer(s.ID+1, "Save it?", "yes") == nil {
		t.Error("took an answer meant for something else")
	}
	if err := a.Answer(s.ID, "Save it?", "yes"); err != nil {
		t.Fatal(err)
	}
	if a.Answer(s.ID, "Save it?", "yes") == nil {
		t.Error("one answer counted twice")
	}
	s = until(t, a, ended)
	if s.Failed || s.Result != "Done." || !sc.closed || s.Steps[0] != "Opening it" || s.Cost < 0.017 || s.Cost > 0.019 {
		t.Fatalf("%+v", s)
	}
	if got := strings.Join(sc.acts, ","); got != "open notepad,typehello,screenshot,keyctrl+s,screenshot" {
		t.Fatal(got)
	}

	q := (*reqs)[1]
	if q["model"] != AgentModel || q["key"] != "Bearer k" || q["fallbacks"] != "default" || !strings.Contains(q["beta"].(string), "server-side-fallback-2026-07-01") ||
		q["thinking"].(map[string]any)["display"] != "updates" || q["output_config"].(map[string]any)["effort"] != "low" {
		t.Error(q)
	}
	if tool := q["tools"].([]any)[0].(map[string]any); len(tool) != 1 || tool["type"] != "computer_toolset_20260801" {
		t.Error(tool)
	}
	if th := content(q, 1)[0].(map[string]any); th["signature"] != "sig" {
		t.Error("thinking not sent back", th)
	}
	res := content(q, -1)
	r1, r2 := res[0].(map[string]any), res[1].(map[string]any)
	if len(res) != 2 || r1["toolset_name"] != nil || r2["toolset_name"] != "computer" || r2["tool_use_id"] != "2" {
		t.Error(res)
	}
	if im := r2["content"].([]any)[1].(map[string]any); im["type"] != "image" || im["source"].(map[string]any)["media_type"] != "image/jpeg" {
		t.Error(im)
	}

	// A follow-up continues the same conversation, unchanged.
	a.Start("make it bold")
	until(t, a, ended)
	before, _ := json.Marshal((*reqs)[2]["messages"])
	after, _ := json.Marshal((*reqs)[3]["messages"])
	if !strings.HasPrefix(string(after), strings.TrimSuffix(string(before), "]")) {
		t.Error("history was rewritten")
	}
}

func TestAgentHaltsBatchAfterFailure(t *testing.T) {
	sc := &screen{fail: "click"}
	a, reqs := ai(t, sc, use("1", "left_click", "computer", `{"coordinate":[1,2]}`)+","+use("2", "type", "computer", `{"text":"x"}`), `{"type":"text","text":"ok"}`)
	a.Start("x")
	until(t, a, ended)
	res := content((*reqs)[1], -1)
	two := res[1].(map[string]any)
	if len(res) != 3 || two["is_error"] != true || two["content"].([]any)[0].(map[string]any)["text"] != haltText || res[2].(map[string]any)["type"] != "image" {
		t.Error(res)
	}
	if strings.Contains(strings.Join(sc.acts, ","), "type") {
		t.Error("kept going after a failure")
	}
}

func TestAgentNoAndStop(t *testing.T) {
	sc := &screen{}
	a, reqs := ai(t, sc, use("1", "ask_user", "", `{"question":"Send?","yes_no":true}`), `{"type":"text","text":"Not sent."}`)
	a.Start("x")
	s := until(t, a, func(s TaskState) bool { return s.Question != "" })
	a.Answer(s.ID, s.Question, "maybe later") // anything but a clear yes is a no
	until(t, a, ended)
	if b, _ := json.Marshal(content((*reqs)[1], -1)); !strings.Contains(string(b), "said no") {
		t.Error(string(b))
	}

	sc.block = true
	a, _ = ai(t, sc, use("1", "screenshot", "computer", `{}`))
	a.Start("x")
	time.Sleep(50 * time.Millisecond)
	a.Stop()
	if s := until(t, a, ended); !s.Failed || s.Result != "Stopped." {
		t.Error(s)
	}
	a, _ = ai(t, &screen{})
	a.Start("x")
	if s := until(t, a, ended); !s.Failed || !strings.Contains(s.Result, "out of credit") {
		t.Error(s)
	}
}

func TestAgentTargets(t *testing.T) {
	for in, want := range map[string]string{"open file manager": "explorer", "Excel": "Excel", "downloads": "shell:Downloads", "https://irctc.co.in/x": "https://irctc.co.in/x", "youtube.com": "https://youtube.com"} {
		if got, err := agentTarget(in); err != nil || got.Value != want {
			t.Error(in, got, err)
		}
	}
	for _, bad := range []string{"cmd", "command prompt", "PowerShell.exe", "wt", "regedit", `C:\Users\x\Downloads\setup.exe`, "setup.exe", `\\evil\x`,
		"file:///c:/windows/system32/cmd.exe", "http://localhost:47800", "javascript://x", ""} {
		if got, err := agentTarget(bad); err == nil {
			t.Error("allowed", bad, got)
		}
	}
}

func TestParseActRejectsNonsense(t *testing.T) {
	for _, c := range [][2]string{{"left_click", `{"coordinate":[1]}`}, {"left_click", `{"coordinate":[-1,2]}`}, {"mouse_move", `{}`}, {"zoom", `{"region":[5,5,5,9]}`},
		{"type", `{}`}, {"key", `{"text":"a","repeat":0}`}, {"wait", `{}`}, {"scroll", `{"scroll_direction":"in"}`}, {"left_click", `{"coordinate":"x"}`}, {"format_disk", `{}`}} {
		if a, _, err := parseAct(c[0], []byte(c[1])); err == nil {
			t.Error(c, a)
		}
	}
	if _, w, err := parseAct("wait", []byte(`{"duration":300}`)); err != nil || w != 30*time.Second {
		t.Error(w, err)
	}
}

func TestTaskCommandsNeedUnlockedLaptop(t *testing.T) {
	st, _, p := setup(t)
	s, _ := st.StartPairing(false, time.Now())
	p.pair(s)
	if code := p.do("device", `{"action":"task.start","text":"x"}`); code != 422 {
		t.Error(code)
	}
	if code := p.do("device", `{"action":"task.status"}`); code != 200 {
		t.Error(code)
	}
	if code := p.do("device", `{"action":"task.answer","task":1,"question":"?","text":"yes"}`); code != 409 {
		t.Error(code)
	}
}
