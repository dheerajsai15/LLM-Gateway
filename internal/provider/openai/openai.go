package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	api "github.com/dheerajsai15/LLM-Gateway/internal/openai"
	"github.com/dheerajsai15/LLM-Gateway/internal/provider"
)

// Provider sends chat completion requests to OpenAI, or to any server with
// the same API, such as the mock.
type Provider struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

var _ provider.Provider = (*Provider)(nil)

// New returns a Provider that sends requests to baseURL with apiKey, using client.
func New(baseURL string, apiKey string, client *http.Client) *Provider {
	return &Provider{baseURL: baseURL, apiKey: apiKey, client: client}
}

func (p *Provider) Name() string { return "openai" }

func (p *Provider) newRequest(ctx context.Context, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create openai request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	return req, nil
}

// ChatCompletion sends req to the OpenAI API and returns the upstream response:
// same status, headers and body. The body calls req.OnUpstreamRead on each
// read with bytes. The caller must close the body. A 200 response that is not
// streamed is read before the return, to report its usage. A stream always
// asks OpenAI for usage, and the usage chunk is dropped again if the client
// did not ask for it.
func (p *Provider) ChatCompletion(ctx context.Context, req provider.Request) (*provider.Response, error) {
	// keepUsage is true when the client asked for the usage chunk itself. If the
	// rewrite fails, the original body goes upstream, and the filter drops nothing.
	body, keepUsage := req.RawBody, true
	if req.Stream {
		if rewritten, clientAsked, err := forceIncludeUsage(req.RawBody); err == nil {
			body, keepUsage = rewritten, clientAsked
		}
	}

	upReq, err := p.newRequest(ctx, body)
	if err != nil {
		return nil, err
	}

	res, err := p.client.Do(upReq)
	if err != nil {
		return nil, fmt.Errorf("upstream request: %w", err)
	}

	if !req.Stream && res.StatusCode == http.StatusOK {
		return readMessage(res, req.OnUpstreamRead, req.ReportUsage)
	}
	// Only a 200 stream is SSE. An error body is JSON, and the filter would
	// drop it.
	if req.Stream && res.StatusCode == http.StatusOK {
		// The filter changes the bytes, so an upstream length would be wrong.
		res.Header.Del("Content-Length")
		return &provider.Response{
			StatusCode: res.StatusCode,
			Header:     res.Header,
			Body:       newUsageFilter(provider.WithReadActivity(res.Body, req.OnUpstreamRead), keepUsage, req.ReportUsage),
		}, nil
	}

	return &provider.Response{
		StatusCode: res.StatusCode,
		Header:     res.Header,
		Body:       provider.WithReadActivity(res.Body, req.OnUpstreamRead),
	}, nil
}

// readMessage reads a whole chat completion from res, reports its usage, and
// returns the same bytes in a new body. If the body has no usage or is not
// valid JSON, nothing is reported, and the client still gets the bytes.
func readMessage(res *http.Response, onRead func(), report func(provider.Usage)) (*provider.Response, error) {
	defer res.Body.Close()
	body, err := io.ReadAll(provider.WithReadActivity(res.Body, onRead))
	if err != nil {
		return nil, fmt.Errorf("read openai message: %w", err)
	}

	var completion struct {
		Usage *api.Usage `json:"usage"`
	}
	if err := json.Unmarshal(body, &completion); err == nil && completion.Usage != nil {
		report(provider.Usage{
			PromptTokens:     completion.Usage.PromptTokens,
			CompletionTokens: completion.Usage.CompletionTokens,
		})
	}

	return &provider.Response{
		StatusCode: res.StatusCode,
		Header:     res.Header,
		Body:       io.NopCloser(bytes.NewReader(body)),
	}, nil
}
