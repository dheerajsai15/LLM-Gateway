package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	api "github.com/dheerajsai15/LLM-Gateway/internal/openai"
	"github.com/dheerajsai15/LLM-Gateway/internal/provider"
	"github.com/dheerajsai15/LLM-Gateway/internal/sse"
)

// forceIncludeUsage returns raw with stream_options.include_usage set to
// true, and whether the client had already set it. All other fields keep
// their original bytes. Only the key order can change, because json.Marshal
// sorts map keys.
func forceIncludeUsage(raw []byte) (body []byte, clientAsked bool, err error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, false, fmt.Errorf("parse request: %w", err)
	}
	// A body of null is valid JSON, but it gives a nil map.
	if fields == nil {
		return nil, false, fmt.Errorf("parse request: body is not a JSON object")
	}

	var options map[string]json.RawMessage
	if s, ok := fields["stream_options"]; ok {
		if err := json.Unmarshal(s, &options); err != nil {
			return nil, false, fmt.Errorf("parse stream_options: %w", err)
		}
	}
	// A missing or null stream_options gives a nil map, and a write to a nil
	// map panics.
	if options == nil {
		options = make(map[string]json.RawMessage)
	}

	if v, ok := options["include_usage"]; ok {
		if err := json.Unmarshal(v, &clientAsked); err != nil {
			return nil, false, fmt.Errorf("parse include_usage: %w", err)
		}
	}

	options["include_usage"] = json.RawMessage("true")
	if fields["stream_options"], err = json.Marshal(options); err != nil {
		return nil, false, fmt.Errorf("marshal stream_options: %w", err)
	}
	if body, err = json.Marshal(fields); err != nil {
		return nil, false, fmt.Errorf("marshal request: %w", err)
	}
	return body, clientAsked, nil
}

// usageFilter is a stream body that reports the usage chunk, and drops it
// when the client did not ask for usage. It reads the next upstream event
// only when Read needs more bytes, so it needs no goroutine.
type usageFilter struct {
	upstream  io.Closer
	events    *sse.Reader
	keepUsage bool
	report    func(provider.Usage)
	buf       []byte
	err       error
}

func newUsageFilter(body io.ReadCloser, keepUsage bool, report func(provider.Usage)) *usageFilter {
	return &usageFilter{upstream: body, events: sse.NewReader(body), keepUsage: keepUsage, report: report}
}

// Read returns the bytes of the waiting event, and reads the next event
// when none are waiting. An upstream error is returned after the waiting
// bytes, so the handler sees the same error as before.
func (f *usageFilter) Read(p []byte) (int, error) {
	// The loop repeats only when next drops an event and leaves buf empty.
	for len(f.buf) == 0 && f.err == nil {
		f.next()
	}
	if len(f.buf) == 0 {
		return 0, f.err
	}
	n := copy(p, f.buf)
	f.buf = f.buf[n:]
	return n, nil
}

// next reads one event into buf. A usage chunk is reported, and buf stays
// empty when that chunk must be dropped. [DONE] is not JSON, so it passes.
func (f *usageFilter) next() {
	ev, err := f.events.Next()
	if err != nil {
		f.err = err
		return
	}

	var chunk struct {
		Usage *api.Usage `json:"usage"`
	}
	if json.Unmarshal(ev.Data, &chunk) == nil && chunk.Usage != nil {
		f.report(provider.Usage{
			PromptTokens:     chunk.Usage.PromptTokens,
			CompletionTokens: chunk.Usage.CompletionTokens,
		})
		if !f.keepUsage {
			return
		}
	}

	// sse.Reader joins data lines with \n, so each line gets its own prefix.
	f.buf = f.buf[:0]
	if ev.Event != "" {
		f.buf = fmt.Appendf(f.buf, "event: %s\n", ev.Event)
	}
	for line := range bytes.SplitSeq(ev.Data, []byte("\n")) {
		f.buf = fmt.Appendf(f.buf, "data: %s\n", line)
	}
	f.buf = append(f.buf, '\n')
}

func (f *usageFilter) Close() error {
	return f.upstream.Close()
}
