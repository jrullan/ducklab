package service

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jrullan/ducklab/internal/agent"
	"github.com/jrullan/ducklab/internal/budget"
	"github.com/jrullan/ducklab/internal/provider"
)

// Check each actual provider request, including retries inside the agent loop.
// The bounded output plus a conservative byte-based prompt allowance lets the
// last request use the remaining budget without committing another full reply.
type coordinatorProvider struct {
	provider.Provider
	tracker                 *budget.Tracker
	inputPrice, outputPrice float64
	defaultOutput           int
}

func (p coordinatorProvider) bounded(req provider.ChatRequest) (provider.ChatRequest, error) {
	wire, err := json.Marshal(req)
	if err != nil {
		return req, err
	}
	input := len(wire)
	limit := p.defaultOutput
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		limit = *req.MaxTokens
	}
	if limit > 0 {
		if _, over := p.tracker.WouldExceed(input, limit, p.inputPrice, p.outputPrice); !over {
			return req, nil
		}
	}
	if reason, over := p.tracker.WouldExceed(input, 1, p.inputPrice, p.outputPrice); over {
		return req, fmt.Errorf("%w: %s", agent.ErrBudgetExceeded, reason)
	}
	low, high := 1, max(1, limit)
	for low < high {
		mid := low + (high-low+1)/2
		if _, over := p.tracker.WouldExceed(input, mid, p.inputPrice, p.outputPrice); over {
			high = mid - 1
		} else {
			low = mid
		}
	}
	req.MaxTokens = &low
	return req, nil
}

func (p coordinatorProvider) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	req, err := p.bounded(req)
	if err != nil {
		return provider.ChatResponse{}, err
	}
	return p.Provider.Chat(ctx, req)
}

func (p coordinatorProvider) ChatStream(ctx context.Context, req provider.ChatRequest, ch chan<- provider.Delta) (provider.ChatResponse, error) {
	req, err := p.bounded(req)
	if err != nil {
		return provider.ChatResponse{}, err
	}
	return p.Provider.ChatStream(ctx, req, ch)
}
