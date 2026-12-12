/*
 * Copyright 2026 CloudWeGo Authors
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"github.com/cloudwego/eino-examples/quickstart/chatwitheino/helpers"
	"github.com/cloudwego/eino-examples/quickstart/chatwitheino/mem"
	"github.com/cloudwego/eino-examples/quickstart/chatwitheino/msgops"
)

func TestRunTurnReplaysToolHistory(t *testing.T) {
	t.Run("Message", testRunTurnReplaysToolHistory[*schema.Message])
	t.Run("AgenticMessage", testRunTurnReplaysToolHistory[*schema.AgenticMessage])
}

func testRunTurnReplaysToolHistory[M adk.MessageType](t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	openSession := func() *mem.Session[M] {
		t.Helper()
		store, err := mem.NewStore[M](dir)
		if err != nil {
			t.Fatal(err)
		}
		session, err := store.GetOrCreate("test")
		if err != nil {
			t.Fatal(err)
		}
		return session
	}

	payload := strings.Repeat("x", 72*1024) + " result tail"
	firstCallChunk := msgops.NewAssistant[M]("", []msgops.ToolCall{{ID: "call-1", Name: "read_file", Args: `{"path":`}})
	secondCallChunk := msgops.NewAssistant[M]("", []msgops.ToolCall{{Args: `"guide.md"}`}})
	if msgops.KindOf[M]() == msgops.KindAgentic {
		for _, chunk := range []M{firstCallChunk, secondCallChunk} {
			any(chunk).(*schema.AgenticMessage).ContentBlocks[0].StreamingMeta = &schema.StreamingMeta{Index: 0}
		}
		any(firstCallChunk).(*schema.AgenticMessage).ContentBlocks[0].Extra["openai-item-id"] = "fc_123"
	}
	agent := &scriptedAgent[M]{events: []*adk.TypedAgentEvent[M]{
		outputEvent(false, firstCallChunk, secondCallChunk),
		outputEvent(true, msgops.NewToolResult[M]("call-1", "read_file", payload)),
		outputEvent(false, msgops.NewAssistant[M]("I read the guide.", nil)),
	}}
	runner := adk.NewTypedRunner[M](adk.TypedRunnerConfig[M]{Agent: agent, EnableStreaming: true})
	var out bytes.Buffer
	if err := runTurn(ctx, runner, openSession(), "Read the guide", helpers.PrintOptions{
		Out: &out, ShowToolCalls: true, ShowToolResults: true, ToolResultMaxLen: 16,
	}); err != nil {
		t.Fatal(err)
	}
	if text := out.String(); !strings.Contains(text, "xxxxxxxxxxxxxxxx...") || strings.Contains(text, "result tail") {
		t.Fatalf("console output should only preview the tool result, got %q", text)
	}

	// Reopen the JSONL file in a separate store and let the real runner receive
	// the model input for a second turn.
	agent.events = nil
	if err := runTurn(ctx, runner, openSession(), "Summarize it", helpers.PrintOptions{Out: io.Discard}); err != nil {
		t.Fatal(err)
	}
	got := agent.input
	if len(got) != 5 {
		t.Fatalf("follow-up received %d messages, want 5", len(got))
	}
	if msgops.UserText(got[0]) != "Read the guide" || msgops.UserText(got[4]) != "Summarize it" {
		t.Fatal("user messages are out of order")
	}
	calls := msgops.ToolCalls(got[1])
	if len(calls) != 1 || calls[0].ID != "call-1" || calls[0].Name != "read_file" || calls[0].Args != `{"path":"guide.md"}` {
		t.Fatalf("replayed calls = %+v, want the complete call", calls)
	}
	if msg, ok := any(got[1]).(*schema.AgenticMessage); ok {
		block := msg.ContentBlocks[0]
		if block.Extra["openai-item-id"] != "fc_123" || block.StreamingMeta != nil {
			t.Fatal("replayed tool call should retain its provider item ID and drop its streaming index")
		}
	}
	results := msgops.ToolResults(got[2])
	if len(results) != 1 || results[0].ID != "call-1" || results[0].Name != "read_file" || results[0].Content != payload {
		t.Fatal("follow-up did not receive the full matching tool result")
	}
	if text := msgops.AssistantText(got[3]); text != "I read the guide." {
		t.Errorf("replayed assistant text = %q", text)
	}
}

func TestRunTurnDoesNotSaveFailedTurn(t *testing.T) {
	ctx := context.Background()
	store, err := mem.NewStore[*schema.Message](t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.GetOrCreate("test")
	if err != nil {
		t.Fatal(err)
	}
	streamErr := errors.New("test stream failed")
	agent := &scriptedAgent[*schema.Message]{events: []*adk.TypedAgentEvent[*schema.Message]{
		outputEvent(false, msgops.NewAssistant[*schema.Message]("", []msgops.ToolCall{{ID: "call-1", Name: "read_file", Args: "{}"}})),
		{Err: streamErr},
	}}
	runner := adk.NewTypedRunner(adk.TypedRunnerConfig[*schema.Message]{Agent: agent, EnableStreaming: true})
	if err := runTurn(ctx, runner, session, "Read the guide", helpers.PrintOptions{Out: io.Discard}); !errors.Is(err, streamErr) {
		t.Fatalf("runTurn error = %v, want %v", err, streamErr)
	}
	if got := len(session.GetMessages()); got != 0 {
		t.Fatalf("saved %d messages from a failed turn, want 0", got)
	}
}

type scriptedAgent[M adk.MessageType] struct {
	events []*adk.TypedAgentEvent[M]
	input  []M
}

func (*scriptedAgent[M]) Name(context.Context) string        { return "test-agent" }
func (*scriptedAgent[M]) Description(context.Context) string { return "emits scripted events" }

func (a *scriptedAgent[M]) Run(_ context.Context, input *adk.TypedAgentInput[M], _ ...adk.AgentRunOption) *adk.AsyncIterator[*adk.TypedAgentEvent[M]] {
	a.input = input.Messages
	iter, generator := adk.NewAsyncIteratorPair[*adk.TypedAgentEvent[M]]()
	for _, event := range a.events {
		generator.Send(event)
	}
	generator.Close()
	return iter
}

func outputEvent[M adk.MessageType](toolResult bool, chunks ...M) *adk.TypedAgentEvent[M] {
	variant := &adk.TypedMessageVariant[M]{
		IsStreaming:   true,
		MessageStream: schema.StreamReaderFromArray(chunks),
	}
	if toolResult {
		if msgops.KindOf[M]() == msgops.KindAgentic {
			variant.AgenticRole = schema.AgenticRoleTypeUser
		} else {
			variant.Role = schema.Tool
		}
	}
	return &adk.TypedAgentEvent[M]{Output: &adk.TypedAgentOutput[M]{MessageOutput: variant}}
}
