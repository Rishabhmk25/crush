package agent

import (
	"context"
	"testing"

	"charm.land/fantasy/v2"
	"charm.land/fantasy/v2/fantasytest"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/stretchr/testify/require"
)

// finishTurn scripts a text reply ending with reason. fantasytest.Turn.Finish
// reads the zero reason as "default", so the uncategorized finish is scripted
// as raw events instead.
func finishTurn(text string, reason fantasy.FinishReason) fantasytest.Turn {
	if reason != fantasy.FinishUnknown {
		return fantasytest.Turn{Parts: []fantasy.Part{fantasy.TextPart(text)}, Finish: reason}
	}
	return fantasytest.Turn{Events: []fantasy.Event{
		{Kind: fantasy.EventStart, Info: &fantasy.ResponseInfo{ID: "fake-1"}},
		{Kind: fantasy.EventPartStart, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText}},
		{Kind: fantasy.EventTextDelta, Index: 0, Delta: text},
		{Kind: fantasy.EventPartEnd, Index: 0, Part: &fantasy.Part{Kind: fantasy.PartText, Text: text}},
		{Kind: fantasy.EventFinish, Finish: fantasy.FinishUnknown},
	}}
}

func finishModel(text string, reason fantasy.FinishReason) *fantasytest.Fake {
	return &fantasytest.Fake{Reply: func(context.Context, int, *fantasy.Request) fantasytest.Turn {
		return finishTurn(text, reason)
	}}
}

// TestSummarizeRecordsTruncatedSummary covers the compaction path:
// a summary cut off by the token limit becomes the record the session
// reads from afterwards, so it must not be filed under a clean
// end_turn.
func TestSummarizeRecordsTruncatedSummary(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	large := finishModel("a summary that stops", fantasy.FinishLength)
	small := textModel("title")
	sa := testSessionAgent(env, large, small, "system").(*sessionAgent)

	sess, err := env.sessions.Create(t.Context(), "session")
	require.NoError(t, err)
	_, err = sa.Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "hi"})
	require.NoError(t, err)
	require.NoError(t, sa.Summarize(t.Context(), sess.ID, sa.Model(), "", ProviderOptions{}, nil))

	msgs, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)
	var summary *message.Message
	for i := range msgs {
		if msgs[i].IsSummaryMessage {
			summary = &msgs[i]
		}
	}
	require.NotNil(t, summary, "compaction must leave a summary message")
	require.Equal(t, message.FinishReasonMaxTokens, summary.FinishReason(),
		"a truncated summary says so instead of pretending the turn ended")
}

// TestFinishReasonMapping locks in the step-finish mapping: the upstream
// finish reason must land on the assistant message, abnormal finishes must
// not be retried, and provider-side early stops must surface as an error
// finish with banner copy rather than a turn that looks like it completed
// normally.
func TestFinishReasonMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		reason      fantasy.FinishReason
		want        message.FinishReason
		wantMessage bool
	}{
		{"length maps to max_tokens", fantasy.FinishLength, message.FinishReasonMaxTokens, false},
		{"unknown maps to error", fantasy.FinishUnknown, message.FinishReasonError, true},
		{"stop maps to end_turn", fantasy.FinishStop, message.FinishReasonEndTurn, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			large := finishModel("partial", tc.reason)
			small := textModel("title")
			sa := testSessionAgent(env, large, small, "system")

			sess, err := env.sessions.Create(t.Context(), "session")
			require.NoError(t, err)
			_, err = sa.Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "hi"})
			require.NoError(t, err,
				"an abnormal finish is a completed turn, not a stream error")

			msgs, err := env.messages.List(t.Context(), sess.ID)
			require.NoError(t, err)
			var asst *message.Message
			for i := range msgs {
				if msgs[i].Role == message.Assistant {
					asst = &msgs[i]
				}
			}
			require.NotNil(t, asst, "the turn must persist an assistant message")

			finish := asst.FinishPart()
			require.NotNil(t, finish)
			require.Equal(t, tc.want, finish.Reason)
			require.Equal(t, "partial", asst.Content().Text,
				"streamed content up to the early stop is kept")
			require.Len(t, large.Requests(), 1,
				"an abnormal finish is not retried")
			if tc.wantMessage {
				require.NotEmpty(t, finish.Message,
					"error-like finishes carry a banner title")
				require.NotEmpty(t, finish.Details,
					"error-like finishes carry banner details")
			}
		})
	}
}
