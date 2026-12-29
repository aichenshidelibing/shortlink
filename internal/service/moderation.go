package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// ModerationService wraps optional AI moderation.
type ModerationService struct {
	mu        sync.RWMutex
	openAIKey string
	enabled   bool
	endpoint  string
	client    *http.Client
	log       *zap.Logger
}

type ModerationConfig struct {
	Enabled    bool   `json:"mod_enabled"`
	OpenAIKey  string `json:"mod_openai_key"`
	AutoDelete bool   `json:"mod_auto_delete"` // auto-delete on high confidence flag
}

func NewModerationService(cfg *ModerationConfig, log *zap.Logger) *ModerationService {
	s := &ModerationService{
		endpoint: "https://api.openai.com/v1/moderations",
		client:   &http.Client{Timeout: 10 * time.Second},
		log:      log,
	}
	if cfg != nil {
		s.ReloadConfig(cfg)
	}
	return s
}

// ReloadConfig updates moderation settings at runtime.
func (s *ModerationService) ReloadConfig(cfg *ModerationConfig) {
	if cfg == nil {
		return
	}
	s.mu.Lock()
	s.enabled = cfg.Enabled && strings.TrimSpace(cfg.OpenAIKey) != ""
	s.openAIKey = strings.TrimSpace(cfg.OpenAIKey)
	s.mu.Unlock()
}

type moderationReq struct {
	Input string `json:"input"`
	Model string `json:"model,omitempty"`
}

type moderationResp struct {
	Results []struct {
		Flagged        bool               `json:"flagged"`
		Categories     map[string]bool    `json:"categories"`
		CategoryScores map[string]float64 `json:"category_scores"`
	} `json:"results"`
}

// CheckURL sends a URL to OpenAI moderation and returns whether it's flagged.
// Returns: (flagged bool, reason string)
func (s *ModerationService) CheckURL(ctx context.Context, input string) (bool, string) {
	if s == nil {
		return false, ""
	}
	s.mu.RLock()
	enabled := s.enabled
	apiKey := s.openAIKey
	endpoint := s.endpoint
	s.mu.RUnlock()

	if !enabled || apiKey == "" {
		return false, ""
	}

	reqBody := moderationReq{Input: input}
	body, _ := json.Marshal(reqBody)

	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(body))
	if err != nil {
		if s.log != nil {
			s.log.Warn("moderation request failed", zap.Error(err))
		}
		return false, ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := s.client.Do(req)
	if err != nil {
		if s.log != nil {
			s.log.Warn("moderation api error", zap.Error(err))
		}
		return false, ""
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if s.log != nil {
			s.log.Warn("moderation api non-2xx status", zap.Int("status", resp.StatusCode))
		}
		return false, ""
	}

	var result moderationResp
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		if s.log != nil {
			s.log.Warn("moderation response decode failed", zap.Error(err))
		}
		return false, ""
	}

	if len(result.Results) > 0 && result.Results[0].Flagged {
		res := result.Results[0]
		var reasons []string
		for cat, flagged := range res.Categories {
			score := res.CategoryScores[cat]
			if flagged || score > 0.5 {
				if score > 0 {
					reasons = append(reasons, fmt.Sprintf("%s(%.0f%%)", cat, score*100))
				} else {
					reasons = append(reasons, cat)
				}
			}
		}
		sort.Strings(reasons)
		if len(reasons) == 0 {
			return true, "flagged"
		}
		return true, strings.Join(reasons, ", ")
	}
	return false, ""
}

// CheckReportText checks report custom text through moderation.
func (s *ModerationService) CheckReportText(ctx context.Context, text string) (bool, string) {
	if s == nil || text == "" {
		return false, ""
	}
	return s.CheckURL(ctx, text)
}
