package mcp

import (
	"sort"
	"strings"

	"github.com/opengits/worker-sidecar/internal/mdpat"
)

const maxTelemetryQueryRunes = 160

// NormalizeTelemetryQuery collapses whitespace and caps length for safe blindspot clustering.
func NormalizeTelemetryQuery(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	collapsed := strings.Join(strings.Fields(trimmed), " ")
	return mdpat.TruncateRunes(collapsed, maxTelemetryQueryRunes, "...")
}

type ToolTokenStats struct {
	ToolName       string
	Calls          int
	AvgTokens      int
	MaxTokens      int
	TruncatedCount int
	BlindSpotCount int
}

type BlindSpotCluster struct {
	Query string
	Count int
}

type TelemetryFlywheelReport struct {
	TotalCalls       int
	AvgTokens        int
	TruncationRate   float64
	BlindSpotRate    float64
	PerTool          []ToolTokenStats
	TopBlindSpots    []BlindSpotCluster
}

// ComputeTelemetryFlywheelSummary aggregates real MCP call telemetry into actionable token-diet
// and blindspot-repair signals without materializing extra DB summary tables.
func ComputeTelemetryFlywheelSummary(entries []CallLogEntry, topBlindSpots int) TelemetryFlywheelReport {
	if len(entries) == 0 {
		return TelemetryFlywheelReport{}
	}
	if topBlindSpots <= 0 {
		topBlindSpots = 10
	}

	type acc struct {
		calls     int
		sumTokens int
		maxTokens int
		truncated int
		blindSpot int
	}
	byTool := make(map[string]*acc)
	blindCounts := make(map[string]int)

	totalTokens := 0
	totalTruncated := 0
	totalBlindSpots := 0

	for _, e := range entries {
		a, ok := byTool[e.ToolName]
		if !ok {
			a = &acc{}
			byTool[e.ToolName] = a
		}
		a.calls++
		a.sumTokens += e.ResponseTokens
		if e.ResponseTokens > a.maxTokens {
			a.maxTokens = e.ResponseTokens
		}
		totalTokens += e.ResponseTokens
		if e.Truncated {
			a.truncated++
			totalTruncated++
		}
		if e.Status == "BLIND_SPOT" || e.Status == "EMPTY_RESULT" {
			a.blindSpot++
			totalBlindSpots++
			if q := strings.ToLower(NormalizeTelemetryQuery(e.QuerySnippet)); q != "" {
				blindCounts[q]++
			}
		}
	}

	perTool := make([]ToolTokenStats, 0, len(byTool))
	for name, a := range byTool {
		perTool = append(perTool, ToolTokenStats{
			ToolName:       name,
			Calls:          a.calls,
			AvgTokens:      a.sumTokens / a.calls,
			MaxTokens:      a.maxTokens,
			TruncatedCount: a.truncated,
			BlindSpotCount: a.blindSpot,
		})
	}
	sort.Slice(perTool, func(i, j int) bool {
		if perTool[i].Calls != perTool[j].Calls {
			return perTool[i].Calls > perTool[j].Calls
		}
		return perTool[i].ToolName < perTool[j].ToolName
	})

	clusters := make([]BlindSpotCluster, 0, len(blindCounts))
	for q, c := range blindCounts {
		clusters = append(clusters, BlindSpotCluster{Query: q, Count: c})
	}
	sort.Slice(clusters, func(i, j int) bool {
		if clusters[i].Count != clusters[j].Count {
			return clusters[i].Count > clusters[j].Count
		}
		return clusters[i].Query < clusters[j].Query
	})
	if len(clusters) > topBlindSpots {
		clusters = clusters[:topBlindSpots]
	}

	n := len(entries)
	return TelemetryFlywheelReport{
		TotalCalls:     n,
		AvgTokens:      totalTokens / n,
		TruncationRate: float64(totalTruncated) / float64(n),
		BlindSpotRate:  float64(totalBlindSpots) / float64(n),
		PerTool:        perTool,
		TopBlindSpots:  clusters,
	}
}
