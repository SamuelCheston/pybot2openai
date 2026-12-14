package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHybridModeContract(t *testing.T) {
	rounds := []hybridRound{{Number: 1, Prompt: "Hello", Reply: "Hi", Module: "greeting", Candidates: []string{"Hi"}, Selected: 0}}
	answer := func(_ context.Context, input turn, limit int, mode string, emit func(string, any)) (hybridResult, error) {
		require.Equal(t, "Hello", input.Prompt)
		require.Equal(t, mode == hybridFAQ, input.FAQ)
		for _, round := range rounds {
			emit("round", round)
		}
		if mode == hybridFAQ {
			return hybridResult{Escalate: true}, nil
		}
		return hybridResult{Answer: "Hi"}, nil
	}
	handler := routerWithHybrid(func(context.Context, turn) (turnResult, error) {
		return turnResult{Reply: "legacy"}, nil
	}, nil, answer)

	for _, body := range []string{
		`{"model":"pybot","messages":[{"role":"user","content":"Hello"}],"pybot_mode":"chat","pybot_experiment":{"faq":true}}`,
		`{"model":"pybot","messages":[{"role":"user","content":"Hello"}],"pybot_mode":"other"}`,
	} {
		require.Equal(t, 400, post(handler, body).Code, body)
	}

	chat := post(handler, `{"model":"pybot-thinking","messages":[{"role":"user","content":"Hello"}],"pybot_mode":"chat"}`)
	require.Equal(t, 200, chat.Code, chat.Body.String())
	var output struct {
		Model   string
		Choices []struct {
			Message map[string]any
			Finish  string `json:"finish_reason"`
		}
	}
	require.NoError(t, json.Unmarshal(chat.Body.Bytes(), &output))
	require.Equal(t, "pybot-thinking", output.Model)
	require.Equal(t, "stop", output.Choices[0].Finish)
	require.Equal(t, "Hi", output.Choices[0].Message["content"])
	require.Len(t, output.Choices[0].Message["pybot_rounds"], 1)
	require.NotContains(t, output.Choices[0].Message, "tool_calls")

	faq := post(handler, `{"model":"pybot-deep-thinking","messages":[{"role":"user","content":"Hello"}],"pybot_mode":"faq","tools":[{"type":"function","function":{"name":"escalate_model","parameters":{"type":"object","properties":{},"additionalProperties":false}}}],"tool_choice":"auto"}`)
	require.Equal(t, 200, faq.Code, faq.Body.String())
	require.NoError(t, json.Unmarshal(faq.Body.Bytes(), &output))
	require.Equal(t, "tool_calls", output.Choices[0].Finish)
	require.Nil(t, output.Choices[0].Message["content"])
	require.Contains(t, faq.Body.String(), `"arguments":"{}","name":"escalate_model"`)
	require.Len(t, output.Choices[0].Message["pybot_rounds"], 1)

	streamed := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Hello"}],"pybot_mode":"chat","stream":true}`)
	require.Equal(t, 200, streamed.Code, streamed.Body.String())
	require.True(t, strings.HasSuffix(streamed.Body.String(), "data:[DONE]\n\n"))
	require.Contains(t, streamed.Body.String(), `"pybot_round":{"area":"meta"`)
	require.Contains(t, streamed.Body.String(), `"content":"Hi"`)

	escalated := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Hello"}],"pybot_mode":"faq","stream":true,"tools":[{"type":"function","function":{"name":"escalate_model","parameters":{"type":"object","properties":{},"additionalProperties":false}}}],"tool_choice":"auto"}`)
	require.Equal(t, 200, escalated.Code, escalated.Body.String())
	require.Contains(t, escalated.Body.String(), `"finish_reason":"tool_calls"`)
	require.NotContains(t, escalated.Body.String(), `"content":"Hi"`)

	legacy := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Hello"}]}`)
	require.Equal(t, 200, legacy.Code, legacy.Body.String())
	require.Contains(t, legacy.Body.String(), `"content":"legacy"`)
	require.NotContains(t, legacy.Body.String(), "pybot_rounds")
}

func TestHybridFAQVerifiesTheSourceQuestion(t *testing.T) {
	var seen turn
	answer := func(_ context.Context, input turn, limit int, mode string, emit func(string, any)) (hybridResult, error) {
		seen = input
		emit("round", hybridRound{Number: 1, Prompt: input.Prompt, Reply: "Hi", Module: faqModule})
		return hybridResult{Answer: "Hi"}, nil
	}
	handler := routerWithHybrid(nil, nil, answer)
	const tool = `"tools":[{"type":"function","function":{"name":"escalate_model","parameters":{"type":"object","properties":{},"additionalProperties":false}}}],"tool_choice":"auto"`

	response := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Where is the website"}],"pybot_mode":"faq","pybot_translation":{"target":"zh","source_question":"官网在哪","faq":[{"index":0,"questions":["Where is the website"],"answer":"Portal home: https://samuelcheston.com"}]},`+tool+`}`)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.Equal(t, "官网在哪", seen.SourcePrompt)
	require.True(t, seen.FAQ)
	require.Equal(t, "Where is the website", seen.Prompt)
	require.Equal(t, []faqCopyEntry{{Index: 0, Questions: []string{"Where is the website"}, Answer: "Portal home: https://samuelcheston.com"}}, seen.FAQEnglish)

	require.Equal(t, 400, post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Where is the website"}],"pybot_mode":"chat","pybot_translation":{"target":"zh"},`+tool+`}`).Code)
}

func TestAdoptFAQVerifiesTheSourceQuestion(t *testing.T) {
	line := func(value int) *int { return &value }
	for _, tc := range []struct {
		name   string
		answer turnResult
		want   string
		adopt  bool
	}{
		{"no verification", turnResult{Module: faqModule, Reply: "A"}, "A", true},
		{"no verification, no hit", turnResult{Module: "greeting", Reply: "hi"}, "", false},
		{
			"same entry and line",
			turnResult{Module: faqModule, Reply: "A", FAQVerified: true, SourceFAQ: "B",
				FAQTrace: []faqTrace{{Entry: 0, Line: line(1)}}, SourceFAQTrace: []faqTrace{{Entry: 0, Line: line(1)}}},
			"B", true,
		},
		{
			"different entries",
			turnResult{Module: faqModule, Reply: "A", FAQVerified: true, SourceFAQ: "B",
				FAQTrace: []faqTrace{{Entry: 0}}, SourceFAQTrace: []faqTrace{{Entry: 1}}},
			"", false,
		},
		{
			"different links",
			turnResult{Module: faqModule, Reply: "A", FAQVerified: true, SourceFAQ: "B",
				FAQTrace: []faqTrace{{Entry: 0, Line: line(0)}}, SourceFAQTrace: []faqTrace{{Entry: 0, Line: line(1)}}},
			"", false,
		},
		{
			"whole answer against one line",
			turnResult{Module: faqModule, Reply: "A", FAQVerified: true, SourceFAQ: "B",
				FAQTrace: []faqTrace{{Entry: 0}}, SourceFAQTrace: []faqTrace{{Entry: 0, Line: line(0)}}},
			"", false,
		},
		{
			"source question only",
			turnResult{Module: "greeting", Reply: "hi", FAQVerified: true, SourceFAQ: "B", SourceFAQTrace: []faqTrace{{Entry: 0}}},
			"B", true,
		},
		{
			"translated question only",
			turnResult{Module: faqModule, Reply: "A", FAQVerified: true, FAQTrace: []faqTrace{{Entry: 0}}},
			"", false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adopted, ok := adoptFAQ(tc.answer, tc.answer.FAQVerified)
			require.Equal(t, tc.adopt, ok)
			require.Equal(t, tc.want, adopted)
		})
	}
}

func TestHybridPromptsKeepTheWholeRequest(t *testing.T) {
	prompts, clauses := hybridPrompts("你好！我叫小林。讲个笑话吧", 8, hybridChat)
	require.Equal(t, []string{"你好！我叫小林。讲个笑话吧", "你好！", "我叫小林。", "讲个笑话吧"}, prompts)
	require.Len(t, clauses, 3)

	prompts, _ = hybridPrompts("官网在哪", 3, hybridFAQ)
	require.Equal(t, []string{"官网在哪"}, prompts)

	prompts, _ = hybridPrompts("麻烦你告诉我官网在哪", 3, hybridFAQ)
	require.Equal(t, []string{"麻烦你告诉我官网在哪", "告诉我官网在哪"}, prompts)

	prompts, _ = hybridPrompts("请告诉我官网在哪", 3, hybridFAQ)
	require.Equal(t, []string{"请告诉我官网在哪"}, prompts)
}

func TestHybridFAQWithRealPyBot(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Python and PyBot")
	}
	w := newWorker(".venv/bin/python")
	defer w.close()
	file := filepath.Join(t.TempDir(), "faq.json")
	require.NoError(t, os.WriteFile(file, []byte(`[
		{"questions":["官网在哪","Where is the website"],"answer":"门户主页：https://samuelcheston.com\n经典版项目档案：https://classic.samuelcheston.com"},
		{"questions":["Vicar 支持哪些平台"],"answer":"Vicar 目前支持 QQ、Telegram、Discord 三个平台。"}
	]`), 0o600))
	faq, err := loadFAQ(file)
	require.NoError(t, err)
	w.faq = faq
	require.NoError(t, w.start(t.Context()))
	handler := routerWithHybrid(w.reply, w.experiment, w.hybrid)
	const tool = `"tools":[{"type":"function","function":{"name":"escalate_model","parameters":{"type":"object","properties":{},"additionalProperties":false}}}],"tool_choice":"auto"`

	for _, tc := range []struct {
		question, want string
		escalate       bool
	}{
		{"请问你们的官方网站在哪里？", "https://samuelcheston.com", false},
		{"官网在哪", "https://samuelcheston.com", false},
		{"麻烦你告诉我官网在哪", "https://samuelcheston.com", false},
		{"Where is the website for Vicar?", "", true},
		{"Vicar 的官网在哪", "", true},
		{"Vicar 2027 年支持哪些平台？", "", true},
		{"Vicar 不支持哪些平台，为什么？", "", true},
		{"这个门户是什么？官网在哪？", "", true},
	} {
		t.Run(tc.question, func(t *testing.T) {
			question, err := json.Marshal(tc.question)
			require.NoError(t, err)
			response := post(handler, `{"model":"pybot-thinking","messages":[{"role":"user","content":`+string(question)+`}],"pybot_mode":"faq",`+tool+`}`)
			require.Equal(t, 200, response.Code, response.Body.String())
			var output struct {
				Choices []struct {
					Message map[string]any
					Finish  string `json:"finish_reason"`
				}
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &output))
			choice := output.Choices[0]
			if tc.escalate {
				require.Equal(t, "tool_calls", choice.Finish)
				require.Nil(t, choice.Message["content"])
				require.Contains(t, response.Body.String(), `"name":"escalate_model"`)
				require.NotContains(t, response.Body.String(), "samuelcheston.com")
				return
			}
			require.Equal(t, "stop", choice.Finish)
			require.Contains(t, choice.Message["content"], tc.want)
			require.NotContains(t, choice.Message, "tool_calls")
			require.NotEmpty(t, choice.Message["pybot_rounds"])
		})
	}

	chat := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"你好"}],"pybot_mode":"chat"}`)
	require.Equal(t, 200, chat.Code, chat.Body.String())
	require.NotContains(t, chat.Body.String(), "samuelcheston.com")

	verified := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Where is the website"}],"pybot_mode":"faq","pybot_translation":{"target":"zh","source_question":"官网在哪"},`+tool+`}`)
	require.Equal(t, 200, verified.Code, verified.Body.String())
	require.Contains(t, verified.Body.String(), "samuelcheston.com")

	conflict := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Where is the website"}],"pybot_mode":"faq","pybot_translation":{"target":"zh","source_question":"Vicar 支持哪些平台"},`+tool+`}`)
	require.Equal(t, 200, conflict.Code, conflict.Body.String())
	var rejected struct {
		Choices []struct {
			Message map[string]any
			Finish  string `json:"finish_reason"`
		}
	}
	require.NoError(t, json.Unmarshal(conflict.Body.Bytes(), &rejected))
	// 逐轮内容保持原样，冲突只拒绝最终正文。
	require.Equal(t, "tool_calls", rejected.Choices[0].Finish)
	require.Nil(t, rejected.Choices[0].Message["content"])
	require.Contains(t, conflict.Body.String(), `"name":"escalate_model"`)

	sourceOnly := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Hello there"}],"pybot_mode":"faq","pybot_translation":{"target":"zh","source_question":"官网在哪"},`+tool+`}`)
	require.Equal(t, 200, sourceOnly.Code, sourceOnly.Body.String())
	require.Contains(t, sourceOnly.Body.String(), "samuelcheston.com")
}

func TestHybridFAQUsesTheEnglishCopy(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Python and PyBot")
	}
	w := newWorker(".venv/bin/python")
	defer w.close()
	file := filepath.Join(t.TempDir(), "faq.json")
	require.NoError(t, os.WriteFile(file, []byte(`[
		{"questions":["官网在哪"],"answer":"门户主页：https://samuelcheston.com"},
		{"questions":["Vicar 支持哪些平台"],"answer":"Vicar 目前支持 QQ、Telegram、Discord 三个平台。"}
	]`), 0o600))
	faq, err := loadFAQ(file)
	require.NoError(t, err)
	w.faq = faq
	require.NoError(t, w.start(t.Context()))
	handler := routerWithHybrid(w.reply, w.experiment, w.hybrid)
	const tool = `"tools":[{"type":"function","function":{"name":"escalate_model","parameters":{"type":"object","properties":{},"additionalProperties":false}}}],"tool_choice":"auto"`
	const copy = `"faq":[{"index":0,"questions":["Where is the website"],"answer":"Portal home: https://samuelcheston.com"}]`

	// 副本按条目和行号关联原答，命中时交付人工原答；逐轮内容保持原样。
	adopted := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Where is the website"}],"pybot_mode":"faq","pybot_translation":{"target":"zh","source_question":"官网在哪",`+copy+`},`+tool+`}`)
	require.Equal(t, 200, adopted.Code, adopted.Body.String())
	var verified struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
				Rounds  []struct {
					Reply string `json:"reply"`
				} `json:"pybot_rounds"`
			}
		}
	}
	require.NoError(t, json.Unmarshal(adopted.Body.Bytes(), &verified))
	require.Equal(t, "门户主页：https://samuelcheston.com", verified.Choices[0].Message.Content)
	require.Contains(t, verified.Choices[0].Message.Rounds[0].Reply, "Portal home")

	// 链接对应关系不一致的条目不进入副本，译问与原问指向不同条目时拒绝该候选。
	broken := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Where is the website"}],"pybot_mode":"faq","pybot_translation":{"target":"zh","source_question":"Vicar 支持哪些平台","faq":[{"index":0,"questions":["Where is the website"],"answer":"Portal home: https://example.com"}]},`+tool+`}`)
	require.Equal(t, 200, broken.Code, broken.Body.String())
	require.Contains(t, broken.Body.String(), `"name":"escalate_model"`)
	require.NotContains(t, broken.Body.String(), "Telegram")

	// 机器译出的同名问法不能覆盖其他条目的人工问法。
	collide := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Vicar 支持哪些平台"}],"pybot_mode":"faq","pybot_translation":{"target":"zh","source_question":"官网在哪","faq":[{"index":0,"questions":["Vicar 支持哪些平台"],"answer":"Portal home: https://samuelcheston.com"}]},`+tool+`}`)
	require.Equal(t, 200, collide.Code, collide.Body.String())
	require.Contains(t, collide.Body.String(), `"name":"escalate_model"`)

	// 独立客户端不带 pybot_translation 时继续使用原数据。
	independent := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"官网在哪"}],"pybot_mode":"faq",`+tool+`}`)
	require.Equal(t, 200, independent.Code, independent.Body.String())
	require.Contains(t, independent.Body.String(), "门户主页")
}

func TestMemorySnapshotAndColdRecovery(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Python and PyBot")
	}
	w := newWorker(".venv/bin/python")
	defer w.close()
	require.NoError(t, w.start(t.Context()))

	first, err := w.reply(t.Context(), turn{History: [][2]string{}, Prompt: "Hi, I'm Sam"})
	require.NoError(t, err)
	require.False(t, first.Memory.Hit)

	history := [][2]string{{"Hi, I'm Sam", first.Reply}}
	second, err := w.reply(t.Context(), turn{History: history, Prompt: "What's my name?"})
	require.NoError(t, err)
	require.True(t, second.Memory.Hit)
	require.Equal(t, 1, second.Memory.Restored)
	require.Equal(t, 0, second.Memory.Replayed)
	require.Contains(t, second.Reply, "Sam")

	// 回译后再译英会改变历史文本，快照不再命中，只能按原文重放。
	edited := [][2]string{{"Hi, I'm Sam", first.Reply + " "}, {"What's my name?", second.Reply}}
	third, err := w.reply(t.Context(), turn{History: edited, Prompt: "Thanks"})
	require.NoError(t, err)
	require.False(t, third.Memory.Hit)
	require.Equal(t, 0, third.Memory.Restored)
	require.Equal(t, 2, third.Memory.Replayed)

	// 冷恢复：进程重建后没有快照，仍按原文重放并记住名字。
	w.close()
	require.NoError(t, w.start(t.Context()))
	cold, err := w.reply(t.Context(), turn{History: history, Prompt: "What's my name?"})
	require.NoError(t, err)
	require.False(t, cold.Memory.Hit)
	require.Equal(t, 0, cold.Memory.Restored)
	require.Equal(t, 1, cold.Memory.Replayed)
	require.Contains(t, cold.Reply, "Sam")
}
