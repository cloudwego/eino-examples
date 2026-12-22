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
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	cbutils "github.com/cloudwego/eino/utils/callbacks"
)

func main() {
	if _, err := run(context.Background(), os.Stdout); err != nil {
		log.Fatal(err)
	}
}

// Only the demo's synthetic tool name and call ID are shown alongside roles.
func describe(msg *schema.Message) string {
	label := string(msg.Role)
	for _, call := range msg.ToolCalls {
		label += fmt.Sprintf(" call=%s id=%s", call.Function.Name, call.ID)
	}
	if msg.Role == schema.Tool {
		label += " result_for=" + msg.ToolCallID
	}
	return label
}

func run(ctx context.Context, out io.Writer) (string, error) {
	type args struct {
		Value int `json:"value"`
	}
	double, err := utils.InferTool("double", "Double an integer", func(_ context.Context, a *args) (int, error) {
		return 2 * a.Value, nil
	})
	if err != nil {
		return "", err
	}
	agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name:        "Calculator",
		Instruction: "Use the double tool.",
		Model:       demoModel{},
		ToolsConfig: adk.ToolsConfig{
			ToolsNodeConfig: compose.ToolsNodeConfig{Tools: []tool.BaseTool{double}},
		},
	})
	if err != nil {
		return "", err
	}

	// Observe the actual input to each model call, including the agent instruction
	// and any tool history added since runner.Run.
	var turn int
	handler := cbutils.NewHandlerHelper().ChatModel(&cbutils.ModelCallbackHandler{
		OnStart: func(ctx context.Context, _ *callbacks.RunInfo, input *model.CallbackInput) context.Context {
			turn++
			fmt.Fprintf(out, "Model input %d:\n", turn)
			for _, msg := range input.Messages {
				fmt.Fprintf(out, "  %s\n", describe(msg))
			}
			return ctx
		},
	}).Handler()

	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: agent, EnableStreaming: true})
	input := []*schema.Message{schema.UserMessage("What is twice 21?")}
	events := runner.Run(ctx, input, adk.WithCallbacks(handler))

	// Keep event order separate from callback timing.
	var outputs strings.Builder
	var answer string
	for {
		event, ok := events.Next()
		if !ok {
			break
		}
		if event.Err != nil {
			return "", event.Err
		}
		if event.Output == nil || event.Output.MessageOutput == nil {
			continue
		}
		// GetMessage drains and closes a stream once, merging tool-call deltas
		// by index. It also handles non-streaming tool results.
		msg, err := event.Output.MessageOutput.GetMessage()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&outputs, "  %s\n", describe(msg))
		if msg.Role == schema.Assistant && len(msg.ToolCalls) == 0 {
			answer = msg.Content
		}
	}
	fmt.Fprint(out, "Runner output:\n", outputs.String())
	return answer, nil
}

// demoModel requests a real local tool, then streams its result back as text.
type demoModel struct{}

func (demoModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	return nil, errors.New("this example requires streaming")
}

func (demoModel) Stream(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	last := input[len(input)-1]
	if last.Role == schema.Tool {
		return schema.StreamReaderFromArray([]*schema.Message{
			schema.AssistantMessage("The answer is ", nil),
			{Content: last.Content},
		}), nil
	}

	index := 0
	return schema.StreamReaderFromArray([]*schema.Message{
		schema.AssistantMessage("", []schema.ToolCall{{
			Index: &index, ID: "call_1", Type: "function",
			Function: schema.FunctionCall{Name: "double", Arguments: `{"value":`},
		}}),
		{ToolCalls: []schema.ToolCall{{
			Index: &index, Function: schema.FunctionCall{Arguments: "21}"},
		}}},
	}), nil
}
