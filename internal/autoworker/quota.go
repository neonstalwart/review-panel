package autoworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// QuotaResult summarizes Gemini 5h and weekly quota against configured minimums.
type QuotaResult struct {
	Remaining5H     float64
	RemainingWeekly float64
	Min5H           float64
	MinWeekly       float64
	OK              bool
	Summary         string
}

type agyUsagePayload struct {
	Status  string `json:"status"`
	Command struct {
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string   `json:"id"`
					RemainingFraction *float64 `json:"remaining_fraction"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// ParseAgyUsage parses `agy usage --json` output and checks Gemini Models quota thresholds.
func ParseAgyUsage(raw []byte, min5h, minWeekly float64) (*QuotaResult, error) {
	var data agyUsagePayload
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("parse agy usage JSON: %w", err)
	}
	if data.Status != "SUCCESS" {
		return nil, fmt.Errorf("agy usage status=%s", data.Status)
	}

	buckets := make(map[string]float64)
	for _, g := range data.Command.Data.Groups {
		if g.Name == "Gemini Models" {
			for _, b := range g.Buckets {
				if b.RemainingFraction != nil {
					buckets[b.ID] = *b.RemainingFraction
				}
			}
		}
	}

	r5, ok5 := buckets["gemini-5h"]
	rw, okW := buckets["gemini-weekly"]
	if !ok5 || !okW {
		keys := make([]string, 0, len(buckets))
		for k := range buckets {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return nil, fmt.Errorf("missing gemini quota buckets: %v", keys)
	}

	summary := fmt.Sprintf(
		"5h=%.1f%% (min %.0f%%), weekly=%.1f%% (min %.0f%%)",
		r5*100, min5h*100, rw*100, minWeekly*100,
	)
	return &QuotaResult{
		Remaining5H:     r5,
		RemainingWeekly: rw,
		Min5H:           min5h,
		MinWeekly:       minWeekly,
		OK:              r5 >= min5h && rw >= minWeekly,
		Summary:         summary,
	}, nil
}

// CheckQuotaCLI invokes `<agyBin> usage --json` and evaluates quota thresholds.
func CheckQuotaCLI(ctx context.Context, agyBin string, min5h, minWeekly float64) (*QuotaResult, error) {
	subCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(subCtx, agyBin, "usage", "--json")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			detail := strings.TrimSpace(string(exitErr.Stderr))
			if detail == "" {
				detail = strings.TrimSpace(string(out))
			}
			if detail != "" {
				return nil, fmt.Errorf("%s usage --json: %w (%s)", agyBin, err, detail)
			}
		}
		return nil, fmt.Errorf("%s usage --json: %w", agyBin, err)
	}
	return ParseAgyUsage(out, min5h, minWeekly)
}
