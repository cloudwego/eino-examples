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
	"strings"
	"testing"
)

func TestStreamingTrace(t *testing.T) {
	var trace strings.Builder
	answer, err := run(t.Context(), &trace)
	if err != nil {
		t.Fatal(err)
	}
	// Both the split tool arguments and the split final text must be joined.
	if answer != "The answer is 42" {
		t.Fatalf("unexpected answer: %q", answer)
	}

	// The trace includes the link between call and result, but no message
	// content, arguments or tool result payload.
	const want = `Model input 1:
  system
  user
Model input 2:
  system
  user
  assistant call=double id=call_1
  tool result_for=call_1
Runner output:
  assistant call=double id=call_1
  tool result_for=call_1
  assistant
`
	if got := trace.String(); got != want {
		t.Fatalf("got:\n%swant:\n%s", got, want)
	}
}
