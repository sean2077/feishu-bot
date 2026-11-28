package gateway

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sean2077/feishu-bot/internal/core"
)

func walkCardButtons(elements []any, visit func(core.Args)) {
	for _, raw := range elements {
		element := argsOf(raw)
		if stringArg(element, "tag") == "button" {
			visit(element)
		}
		children, _ := element["elements"].([]any)
		walkCardButtons(children, visit)
		columns, _ := element["columns"].([]any)
		for _, rawColumn := range columns {
			children, _ := argsOf(rawColumn)["elements"].([]any)
			walkCardButtons(children, visit)
		}
	}
}

func TestCardButtonsDeclareCallbackBehaviors(t *testing.T) {
	cards := []core.Args{
		approvalCard("request-id", &approval{kind: "permission", summary: "操作摘要"}),
		approvalCard("request-id", &approval{
			kind:     "question",
			revision: "revision-id",
			questions: []question{{
				Question: "请选择",
				Options:  []questionOption{{Label: "A"}, {Label: "B"}},
			}},
		}),
	}
	for _, card := range cards {
		body := argsOf(card["body"])
		elements, _ := body["elements"].([]any)
		buttons := 0
		walkCardButtons(elements, func(element core.Args) {
			buttons++
			if _, exists := element["value"]; exists {
				t.Fatalf("card JSON 2.0 button must not use a top-level value: %#v", element)
			}
			behaviors, ok := element["behaviors"].([]any)
			if !ok || len(behaviors) != 1 {
				t.Fatalf("button is missing a callback behavior: %#v", element)
			}
			behavior := argsOf(behaviors[0])
			value := argsOf(behavior["value"])
			if stringArg(behavior, "type") != "callback" || stringArg(value, "request") != "request-id" {
				t.Fatalf("button callback behavior is invalid: %#v", element)
			}
		})
		if buttons == 0 {
			t.Fatal("card has no interactive buttons")
		}
	}
}

func TestQuestionActionsShareOneRow(t *testing.T) {
	card := approvalCard("request-id", &approval{
		kind:      "question",
		revision:  "revision-id",
		questions: []question{{Question: "请选择", Options: []questionOption{{Label: "A"}}}},
	})
	elements, _ := questionForm(card)["elements"].([]any)
	rows := 0
	for _, raw := range elements {
		element := argsOf(raw)
		if stringArg(element, "tag") != "column_set" {
			continue
		}
		rows++
		columns, _ := element["columns"].([]any)
		if len(columns) != 2 {
			t.Fatalf("action row has %d columns, want 2", len(columns))
		}
		labels := []string{}
		for _, rawColumn := range columns {
			children, _ := argsOf(rawColumn)["elements"].([]any)
			if len(children) != 1 {
				t.Fatalf("column has %d elements, want 1", len(children))
			}
			button := argsOf(children[0])
			if stringArg(button, "tag") != "button" || stringArg(button, "width") != "fill" {
				t.Fatalf("column does not contain a filled button: %#v", button)
			}
			if stringArg(button, "form_action_type") != "submit" || stringArg(button, "name") == "" {
				t.Fatalf("form button does not submit the local fields: %#v", button)
			}
			labels = append(labels, stringArg(argsOf(button["text"]), "content"))
		}
		if strings.Join(labels, ",") != "提交回答,取消" {
			t.Fatalf("action row labels = %v", labels)
		}
	}
	if rows != 1 {
		t.Fatalf("question card has %d action rows, want 1", rows)
	}
}

func TestQuestionSelectorsKeepChoicesLocalUntilSubmission(t *testing.T) {
	card := approvalCard("request-id", &approval{
		kind: "question", session: "session-id", revision: "revision-id",
		questions: []question{{Question: "请选择", Options: []questionOption{{Label: "A", Description: "选项说明"}, {Label: "B"}}}},
	})
	elements, _ := questionForm(card)["elements"].([]any)
	var selector core.Args
	for _, raw := range elements {
		element := argsOf(raw)
		if stringArg(element, "tag") == "select_static" {
			selector = element
		}
	}
	if selector == nil || selector["behaviors"] != nil || selector["initial_option"] != nil || selector["selected_values"] != nil {
		t.Fatalf("selector must collect a fresh local draft without intermediate callbacks: %#v", selector)
	}
	options, _ := selector["options"].([]any)
	if len(options) != 2 || stringArg(argsOf(options[0]), "value") != "0" || stringArg(argsOf(options[1]), "value") != "1" {
		t.Fatalf("selector lost stable option identities: %#v", options)
	}
	value := cardValue(card, "提交回答")
	if value["session"] != "session-id" || value["revision"] != "revision-id" || value["request"] != "request-id" {
		t.Fatalf("form submission lost its request binding: %#v", value)
	}
}

func replyCardStatus(t *testing.T, card core.Args) (text, color string) {
	t.Helper()
	if _, exists := card["header"]; exists {
		t.Fatal("reply card must not declare a header")
	}
	elements, _ := argsOf(card["body"])["elements"].([]any)
	if len(elements) == 0 {
		t.Fatal("reply card has no body elements")
	}
	row := argsOf(elements[0])
	if stringArg(row, "tag") != "column_set" {
		t.Fatalf("first element tag = %q, want column_set", stringArg(row, "tag"))
	}
	columns, _ := row["columns"].([]any)
	if len(columns) != 2 {
		t.Fatalf("status row has %d columns, want 2", len(columns))
	}
	left, _ := argsOf(columns[0])["elements"].([]any)
	if len(left) != 1 || !strings.Contains(stringArg(argsOf(left[0]), "content"), "飞书助手") {
		t.Fatalf("status row has no assistant label: %#v", left)
	}
	right, _ := argsOf(columns[1])["elements"].([]any)
	if len(right) != 1 {
		t.Fatalf("status row has %d right elements, want 1", len(right))
	}
	textArgs := argsOf(argsOf(right[0])["text"])
	return stringArg(textArgs, "content"), stringArg(textArgs, "text_color")
}

func TestReplyCardUsesCompactStatusRowAndCollapsedThinking(t *testing.T) {
	card := replyCard("处理中", "", []string{"first", "second", "third"}, 5, false, replyDetails{Model: "example-model"}, time.Second, true)
	status, color := replyCardStatus(t, card)
	if status != "思考中" || color != "blue" {
		t.Fatalf("status = %q/%q, want 思考中/blue", status, color)
	}
	elements, _ := argsOf(card["body"])["elements"].([]any)
	if len(elements) != 3 {
		t.Fatalf("reply card has %d elements, want status/answer/reasoning", len(elements))
	}
	if answer := argsOf(elements[1]); stringArg(answer, "element_id") != "reply_answer" {
		t.Fatalf("second element is not reply_answer: %#v", answer)
	}
	panel := argsOf(elements[2])
	if stringArg(panel, "tag") != "collapsible_panel" || boolArg(panel, "expanded") {
		t.Fatalf("thinking panel = %#v, want a collapsed collapsible_panel", panel)
	}
	if _, exists := panel["background_color"]; exists {
		t.Fatal("thinking panel still has a background color")
	}
	if _, exists := panel["border"]; exists {
		t.Fatal("thinking panel still has a border")
	}
	title := argsOf(argsOf(panel["header"])["title"])
	if stringArg(title, "content") != "思考过程 · 5 步" {
		t.Fatalf("thinking title = %q", stringArg(title, "content"))
	}
	steps, _ := panel["elements"].([]any)
	if len(steps) != 4 {
		t.Fatalf("thinking panel has %d elements, want hidden notice + 3 steps", len(steps))
	}
	if hidden := stringArg(argsOf(argsOf(steps[0])["text"]), "content"); hidden != "另有 2 步未显示" {
		t.Fatalf("hidden-step notice = %q", hidden)
	}
}

func TestReplyCardThinkingUsesUploadedGIFIcon(t *testing.T) {
	card := buildReplyCard(defaultCardTitle, "处理中", "", nil, 0, false, replyDetails{ThinkingIconKey: "img_test"}, time.Second, true)
	elements, _ := argsOf(card["body"])["elements"].([]any)
	columns, _ := argsOf(elements[0])["columns"].([]any)
	right, _ := argsOf(columns[1])["elements"].([]any)
	icon := argsOf(argsOf(right[0])["icon"])
	if stringArg(icon, "tag") != "custom_icon" || stringArg(icon, "img_key") != "img_test" {
		t.Fatalf("thinking GIF icon = %#v", icon)
	}
	if strings.Contains(jsonText(card), "loading_outlined") {
		t.Fatal("uploaded GIF icon still rendered the static fallback")
	}
}

func TestThinkingIconUploadCachesKey(t *testing.T) {
	tr := &fakeTransport{thinkingKey: "img_test"}
	g := &Gateway{transport: tr, ctx: context.Background()}
	g.ensureThinkingIcon(context.Background())
	if got := g.thinkingIcon(); got != "img_test" {
		t.Fatalf("thinking icon key = %q", got)
	}
	tr.thinkingKey = "img_other"
	g.ensureThinkingIcon(context.Background())
	if got := g.thinkingIcon(); got != "img_test" {
		t.Fatalf("thinking icon key changed after load: %q", got)
	}
	fallback := &Gateway{transport: &fakeTransport{}, ctx: context.Background()}
	fallback.ensureThinkingIcon(context.Background())
	if got := fallback.thinkingIcon(); got != "" {
		t.Fatalf("failed upload should fall back to static icon: %q", got)
	}
}

func TestReplyCardStatusColors(t *testing.T) {
	cases := []struct {
		name, title, wantText, wantColor, wantIcon string
		final, success                             bool
		total                                      int
	}{
		{"processing", "处理中", "处理中", "blue", "loading_outlined", false, true, 0},
		{"thinking", "处理中", "思考中", "blue", "loading_outlined", false, true, 1},
		{"waiting", "等待审批", "等待审批", "orange", "alarm-clock_outlined", false, true, 0},
		{"answered", "回复", "已回复", "green", "succeed_filled", true, true, 0},
		{"failed", "执行失败", "执行失败", "red", "error_filled", true, false, 0},
		{"stopped", "已停止", "已停止", "grey", "stop_outlined", true, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			card := replyCard(tc.title, "answer", nil, tc.total, tc.final, replyDetails{}, time.Second, tc.success)
			text, color := replyCardStatus(t, card)
			if text != tc.wantText || color != tc.wantColor {
				t.Fatalf("status = %q/%q, want %q/%q", text, color, tc.wantText, tc.wantColor)
			}
			elements, _ := argsOf(card["body"])["elements"].([]any)
			columns, _ := argsOf(elements[0])["columns"].([]any)
			right, _ := argsOf(columns[1])["elements"].([]any)
			icon := argsOf(argsOf(right[0])["icon"])
			if stringArg(icon, "tag") != "standard_icon" || stringArg(icon, "token") != tc.wantIcon || stringArg(icon, "color") != tc.wantColor {
				t.Fatalf("status icon = %#v, want %s/%s", icon, tc.wantIcon, tc.wantColor)
			}
		})
	}
}

func TestReplyCardFooterIsCompactAndTerminalOnly(t *testing.T) {
	streaming := replyCard("处理中", "partial", nil, 0, false, replyDetails{Model: "m"}, 3*time.Second, true)
	if strings.Contains(jsonText(streaming), "⏱") {
		t.Fatal("streaming card must not render elapsed time")
	}
	final := replyCard("回复", "done", nil, 0, true, replyDetails{Model: "m", ProjectPath: "/work/demo"}, 3*time.Second, true)
	if strings.Contains(jsonText(final), `"tag":"hr"`) {
		t.Fatal("reply card must not declare its own divider")
	}
	var meta, path string
	elements, _ := argsOf(final["body"])["elements"].([]any)
	for _, raw := range elements {
		element := argsOf(raw)
		if stringArg(element, "tag") != "markdown" {
			continue
		}
		content := stringArg(element, "content")
		if strings.Contains(content, "⏱") {
			meta = content
		}
		if content == "/work/demo" {
			path = content
		}
	}
	if meta != "⏱ 3.0 秒 · m · ctx 未知" {
		t.Fatalf("metadata = %q", meta)
	}
	if path != "/work/demo" {
		t.Fatalf("project path = %q", path)
	}
}

func TestReplyCardTitleIncludesSessionLabel(t *testing.T) {
	f := newFixture(t, func(c *core.Config) { c.CardTitle = "MOMO" })
	r := f.room()
	s, err := f.s.Session(r.Key)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.g.replyCardTitle(r, s.ID); got != "MOMO" {
		t.Fatalf("unnamed session title = %q", got)
	}
	if err = f.s.SetNativeTitle(r.Key, s.ID, "自动标题"); err != nil {
		t.Fatal(err)
	}
	if got := f.g.replyCardTitle(r, s.ID); got != "MOMO · 自动标题" {
		t.Fatalf("native title suffix = %q", got)
	}
	if err = f.s.RenameSession(r.Key, s.ID, "显式名称"); err != nil {
		t.Fatal(err)
	}
	if got := f.g.replyCardTitle(r, s.ID); got != "MOMO · 显式名称" {
		t.Fatalf("renamed session title = %q", got)
	}
	label := displaySessionLabel(strings.Repeat("长", replyTitleNameRunes+6))
	if utf8.RuneCountInString(label) != replyTitleNameRunes || !strings.HasSuffix(label, "…") {
		t.Fatalf("long session label = %q", label)
	}
	card, _ := boundedReplyCardTitle(f.g.replyCardTitle(r, s.ID), "回复", "answer", nil, 0, true, replyDetails{}, time.Second, true, nil)
	if text := jsonText(card); !strings.Contains(text, "**MOMO · 显式名称**") {
		t.Fatalf("reply card title = %s", text)
	}
}

func TestReplyCardTitleUsesAdoptedSessionName(t *testing.T) {
	f := newFixture(t, func(c *core.Config) { c.CardTitle = "MOMO" })
	r := f.room()
	native := "11111111-2222-3333-4444-555555555555"
	record, _, err := f.s.BeginAdoption(native, "member", f.c.DataDir, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.BindAdoptionRoot(native, r.Key, "om_root", "session-adopted", f.c.DataDir, false, record.Created); err != nil {
		t.Fatal(err)
	}
	if err = f.s.SetAdoptionSessionName(native, "ota-opus"); err != nil {
		t.Fatal(err)
	}
	if got := f.g.replyCardTitle(r, "session-adopted"); got != "MOMO · ota-opus" {
		t.Fatalf("adopted session title = %q", got)
	}
	// The adopted name belongs to its own session only.
	if got := f.g.replyCardTitle(r, "other-session"); got != "MOMO" {
		t.Fatalf("adopted name leaked to another session: %q", got)
	}
}

func TestConfigurableCardTitleAndLegacyRow(t *testing.T) {
	if text := jsonText(replyCard("回复", "answer", nil, 0, true, replyDetails{}, time.Second, true)); !strings.Contains(text, "**飞书助手**") {
		t.Fatalf("default title missing: %s", text)
	}
	custom, _ := boundedReplyCardTitle("MOMO", "回复", "answer", nil, 0, true, replyDetails{}, time.Second, true, nil)
	if text := jsonText(custom); !strings.Contains(text, "**MOMO**") || strings.Contains(text, "**飞书助手**") {
		t.Fatalf("configured title = %s", text)
	}
	escaped, _ := boundedReplyCardTitle("A*B_[C]", "回复", "answer", nil, 0, true, replyDetails{}, time.Second, true, nil)
	if text := jsonText(escaped); !strings.Contains(text, `A\\*B\\_\\[C\\]`) {
		t.Fatalf("markdown was not escaped: %s", text)
	}
	legacy := replyStatusRowContent(defaultCardTitle, legacyReplyStatusContent(replyDoneText), "green", nil)
	delete(legacy, "element_id")
	if !legacyReplyStatusRow(legacy) {
		t.Fatal("legacy status row was not pinned to the default title")
	}
	legacyCard := core.Args{"body": core.Args{"elements": []any{legacy, core.Args{"tag": "markdown", "element_id": "reply_answer", "content": "answer"}}}}
	if !replyCardDone(legacyCard) {
		t.Fatal("legacy done card was not recognized")
	}
	updated := setReplyCardStatus(legacyCard, "MOMO", replyDoneText, "green")
	if text := jsonText(updated); !strings.Contains(text, "**MOMO**") || !replyCardDone(updated) {
		t.Fatalf("legacy status was not rewritten with the configured title: %s", text)
	}
}
