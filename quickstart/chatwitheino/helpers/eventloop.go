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

package helpers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cloudwego/eino/adk"

	"github.com/cloudwego/eino-examples/quickstart/chatwitheino/msgops"
)

// PrintOptions controls how PrintAndCollect renders agent events.
type PrintOptions struct {
	ShowToolCalls    bool
	ShowToolResults  bool
	CaptureInterrupt bool
	ToolResultMaxLen int
	Out              io.Writer
	Err              io.Writer
}

// PrintResult contains the assistant text collected from an event stream.
type PrintResult struct {
	AssistantText string
	InterruptInfo *adk.InterruptInfo
}

// PrintAndCollect prints an agent event stream and returns the assistant text.
func PrintAndCollect[M adk.MessageType](
	events *adk.AsyncIterator[*adk.TypedAgentEvent[M]],
	opts PrintOptions,
) (PrintResult, error) {
	return printAndCollect(events, opts, nil)
}

// PrintAndCollectMessages prints agent events and returns the complete messages
// in event order. Streaming chunks are merged before a message is collected.
func PrintAndCollectMessages[M adk.MessageType](
	events *adk.AsyncIterator[*adk.TypedAgentEvent[M]],
	opts PrintOptions,
) ([]M, error) {
	var messages []M
	if _, err := printAndCollect(events, opts, func(msg M) {
		messages = append(messages, msg)
	}); err != nil {
		return nil, err
	}
	return messages, nil
}

func printAndCollect[M adk.MessageType](
	events *adk.AsyncIterator[*adk.TypedAgentEvent[M]],
	opts PrintOptions,
	collect func(M),
) (PrintResult, error) {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	errOut := opts.Err
	if errOut == nil {
		errOut = os.Stderr
	}
	toolResultMaxLen := opts.ToolResultMaxLen
	if toolResultMaxLen == 0 {
		toolResultMaxLen = 200
	}

	var sb strings.Builder
	var interruptInfo *adk.InterruptInfo

	for {
		event, ok := events.Next()
		if !ok {
			break
		}
		if event.Err != nil {
			if LogModelRetry(errOut, event.Err) {
				continue
			}
			return PrintResult{}, event.Err
		}

		if opts.CaptureInterrupt && event.Action != nil && event.Action.Interrupted != nil {
			interruptInfo = event.Action.Interrupted
			continue
		}

		if event.Output == nil || event.Output.MessageOutput == nil {
			continue
		}

		mv := event.Output.MessageOutput
		toolResult := msgops.VariantIsToolResult(mv)
		if toolResult && (!mv.IsStreaming || collect == nil) {
			if collect != nil && !msgops.IsNil(mv.Message) {
				collect(mv.Message)
			}
			content, _, _ := msgops.DrainToolResult(mv)
			if opts.ShowToolResults {
				fmt.Fprintf(out, "[tool result] %s\n", Truncate(content, toolResultMaxLen))
			}
			continue
		}

		if mv.IsStreaming {
			if mv.MessageStream == nil {
				continue
			}
			mv.MessageStream.SetAutomaticClose()
			var accumulatedToolCalls []msgops.ToolCall
			var chunks []M
			streamPrefix := sb.String()
			streamWillRetry := false
			for {
				frame, err := mv.MessageStream.Recv()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					if LogModelRetry(errOut, err) {
						sb.Reset()
						sb.WriteString(streamPrefix)
						accumulatedToolCalls = nil
						streamWillRetry = true
						break
					}
					return PrintResult{}, err
				}
				if msgops.IsNil(frame) {
					continue
				}
				if collect != nil {
					chunks = append(chunks, frame)
				}
				if toolResult {
					continue
				}
				if text := msgops.AssistantDeltaText(frame); text != "" {
					sb.WriteString(text)
					fmt.Fprint(out, text)
				}
				if opts.ShowToolCalls && collect == nil {
					if calls := msgops.ToolCalls(frame); len(calls) > 0 {
						accumulatedToolCalls = append(accumulatedToolCalls, calls...)
					}
				}
			}
			if streamWillRetry {
				continue
			}
			if len(chunks) > 0 {
				msg, err := msgops.ConcatChunks(chunks)
				if err != nil {
					return PrintResult{}, fmt.Errorf("merge agent message stream: %w", err)
				}
				if msgops.HasContent(msg) || toolResult {
					collect(msg)
				}
				if toolResult && opts.ShowToolResults {
					fmt.Fprintf(out, "[tool result] %s\n", Truncate(msgops.Text(msg), toolResultMaxLen))
				}
				if opts.ShowToolCalls && !toolResult {
					accumulatedToolCalls = msgops.ToolCalls(msg)
				}
			}
			if toolResult {
				continue
			}
			if opts.ShowToolCalls {
				for _, tc := range accumulatedToolCalls {
					if tc.Name != "" && tc.Args != "" {
						fmt.Fprintf(out, "\n[tool call] %s(%s)\n", tc.Name, tc.Args)
					}
				}
			}
			fmt.Fprintln(out)
			continue
		}

		if msgops.IsNil(mv.Message) {
			continue
		}
		if collect != nil && msgops.HasContent(mv.Message) {
			collect(mv.Message)
		}
		content := msgops.AssistantText(mv.Message)
		sb.WriteString(content)
		fmt.Fprintln(out, content)
		if opts.ShowToolCalls {
			for _, tc := range msgops.ToolCalls(mv.Message) {
				fmt.Fprintf(out, "[tool call] %s(%s)\n", tc.Name, tc.Args)
			}
		}
	}

	return PrintResult{
		AssistantText: sb.String(),
		InterruptInfo: interruptInfo,
	}, nil
}

// Truncate shortens long strings for console output. JSON strings are compacted
// first so tool results remain readable in narrow terminals.
func Truncate(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	if compacted := compactJSON(s); compacted != "" {
		s = compacted
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "..."
}

func compactJSON(s string) string {
	var result bytes.Buffer
	if err := json.Compact(&result, []byte(s)); err != nil {
		return ""
	}
	return result.String()
}
