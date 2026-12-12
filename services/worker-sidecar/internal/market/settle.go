package market

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	BatchSize  = 50
	MaxBatches = 10
)

type Config struct {
	ContentDualWrite bool
	ChunkerMaxTokens int
	ChunkerOverlap   int
}

func AuditEveryNSwaps() int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("UPDATE_AUDIT_EVERY_N_SWAPS"))); err == nil && v > 0 {
		return v
	}
	return 10
}

// Calibrated AST quality floor without regex prose inflation.
func QualityFloor() int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("UPDATE_QUALITY_FLOOR"))); err == nil && v > 0 {
		return v
	}
	return 60
}

type TrialRow struct {
	ID              string
	RepositoryID    string
	DocumentID      string
	Path            string
	ToSha           string
	ClaimedBy       *string
	StagedContentID string
	StagedModel     *string
}

type PipelineScoreDoc struct {
	Path        string
	OwnerUserID string
	Status      string
	Content     string
}

type RepoAuditMeta struct {
	Owner          string
	IngestMode     string
	SourceType     string
	Preset         string
	TargetLanguage string
}

func ParseRepoAuditMeta(owner string, rawProfileJSON string) RepoAuditMeta {
	meta := RepoAuditMeta{Owner: strings.TrimSpace(owner)}
	trimmed := strings.TrimSpace(rawProfileJSON)
	if trimmed == "" || trimmed == "null" {
		return meta
	}
	var payload struct {
		IngestMode          string `json:"ingestMode"`
		SourceType          string `json:"sourceType"`
		TranscriptionPreset string `json:"transcriptionPreset"`
		EditionPreset       string `json:"editionPreset"`
		TargetLanguage      string `json:"targetLanguage"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return meta
	}
	meta.IngestMode = strings.TrimSpace(payload.IngestMode)
	meta.SourceType = strings.TrimSpace(payload.SourceType)
	if strings.TrimSpace(payload.TranscriptionPreset) != "" {
		meta.Preset = strings.TrimSpace(payload.TranscriptionPreset)
	} else {
		meta.Preset = strings.TrimSpace(payload.EditionPreset)
	}
	meta.TargetLanguage = strings.TrimSpace(payload.TargetLanguage)
	return meta
}

type PipelineDimensionItem struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Score  int    `json:"score"`
	Detail string `json:"detail"`
}

type ActiveJobDoc struct {
	Title string `json:"title"`
}

type ActiveJobView struct {
	ID            string        `json:"id"`
	DocumentID    string        `json:"documentId"`
	Path          string        `json:"path"`
	Status        string        `json:"status"`
	Kind          string        `json:"kind"`
	FromSha       string        `json:"fromSha"`
	ToSha         string        `json:"toSha"`
	ClaimedBy     *string       `json:"claimedBy"`
	VoteDeadline  *time.Time    `json:"voteDeadline"`
	FrozenCredits int           `json:"frozenCredits"`
	Document      *ActiveJobDoc `json:"document,omitempty"`
}

type ClaimResult struct {
	FrozenCredits int `json:"frozenCredits"`
}

type RelaySettleInput struct {
	JobID           string
	UserID          string
	DocumentID      string
	RepositoryID    string
	StagedContentID string
	StagedModel     string
	ToSha           string
	DualWrite       bool
}

type RelayJobView struct {
	ID           string `json:"id"`
	RepositoryID string `json:"repositoryId"`
	Kind         string `json:"kind"`
	Status       string `json:"status"`
}

type RetranslateJobInput struct {
	RepositoryID    string
	DocumentID      string
	Path            string
	GitSha          string
	UserID          string
	StagedContentID string
	StagedModel     string
}

type CreateStaleJobsInput struct {
	RepositoryID string
	FromSha      string
	ToSha        string
	Paths        []string
}

type JobAuthInfo struct {
	ID           string `json:"id"`
	RepositoryID string `json:"repositoryId"`
	Kind         string `json:"kind"`
	Status       string `json:"status"`
	IsPublic     bool   `json:"isPublic"`
}

type Store interface {
	Sweeper
	ListExpiredMarketTrials(ctx context.Context, now time.Time, excludeIDs []string, take int) ([]TrialRow, error)
	SettleSwapTx(ctx context.Context, job TrialRow, stagedContent string, dualWrite bool) (bool, error)
	LoadStagedContent(ctx context.Context, contentID string) (string, error)
	RecordMarketSettledEvent(ctx context.Context, claimedBy *string, jobID string)
	IncrementAutoSwapCount(ctx context.Context, repositoryID string) (int, error)
	SetQualityHold(ctx context.Context, repositoryID string) error

	PostSwapDocument(ctx context.Context, repositoryID, documentID, content string) error
	LoadPipelineScoreInputs(ctx context.Context, repositoryID string) (chapterCount int, meta RepoAuditMeta, docs []PipelineScoreDoc, err error)

	ListActiveJobs(ctx context.Context, repoID string) ([]ActiveJobView, error)
	GetJobAuthInfo(ctx context.Context, id string) (*JobAuthInfo, error)
	ClaimJob(ctx context.Context, jobID, userID string, ttlMinutes int) (*ClaimResult, error)
	ReleaseClaim(ctx context.Context, jobID, userID string) error
	ExtendClaim(ctx context.Context, jobID, userID string, ttlMinutes int) (bool, error)
	SettleRelayTx(ctx context.Context, input RelaySettleInput) error
	MarkJobFailed(ctx context.Context, jobID, userID, errMsg string) error
	EnsureRelayJob(ctx context.Context, documentID string) (*RelayJobView, error)
	CreateRetranslateJob(ctx context.Context, input RetranslateJobInput) error
	CreateStaleJobs(ctx context.Context, input CreateStaleJobsInput) (int, error)
}

func SettleExpiredMarketTrials(ctx context.Context, cfg Config, store Store, onIndexRefresh func(repoID string)) (swapped, rejected int) {
	now := time.Now().UTC()
	processed := map[string]bool{}
	for batch := 0; batch < MaxBatches; batch++ {
		var exclude []string
		for id := range processed {
			exclude = append(exclude, id)
		}
		trials, err := store.ListExpiredMarketTrials(ctx, now, exclude, BatchSize)
		if err != nil {
			log.Printf("[market-settle] list expired trials failed: %v", err)
			return
		}
		if len(trials) == 0 {
			return
		}
		for _, job := range trials {
			processed[job.ID] = true
			if swapInJob(ctx, cfg, store, job, onIndexRefresh) {
				swapped++
			}
		}
		if len(trials) < BatchSize {
			return
		}
	}
	return
}

func swapInJob(ctx context.Context, cfg Config, store Store, job TrialRow, onIndexRefresh func(repoID string)) bool {
	if strings.TrimSpace(job.StagedContentID) == "" {
		return false
	}
	stagedContent, err := store.LoadStagedContent(ctx, job.StagedContentID)
	if err != nil {
		log.Printf("[market-settle] staged content load failed for %s: %v (swap blocked, fail-closed)", job.ID, err)
		return false
	}
	// Abort swap when staged content is missing or empty so documents never promote with NULL content.
	if strings.TrimSpace(stagedContent) == "" {
		log.Printf("[market-settle] staged content empty for %s (swap blocked, fail-closed)", job.ID)
		return false
	}

	ok, err := store.SettleSwapTx(ctx, job, stagedContent, cfg.ContentDualWrite)
	if err != nil {
		log.Printf("[market-settle] swap tx failed for %s: %v", job.ID, err)
		return false
	}
	if !ok {
		return false
	}
	store.RecordMarketSettledEvent(ctx, job.ClaimedBy, job.ID)
	postSwapJob(ctx, cfg, store, job, stagedContent, onIndexRefresh)
	return true
}

func postSwapJob(ctx context.Context, _ Config, store Store, job TrialRow, content string, onIndexRefresh func(repoID string)) {
	if strings.TrimSpace(content) != "" {
		if err := store.PostSwapDocument(ctx, job.RepositoryID, job.DocumentID, content); err != nil {
			log.Printf("[market-settle] post-swap document rebuild degraded for %s: %v", job.DocumentID, err)
		}
	}
	if onIndexRefresh != nil {
		onIndexRefresh(job.RepositoryID)
	}

	count, err := store.IncrementAutoSwapCount(ctx, job.RepositoryID)
	if err != nil {
		log.Printf("[market-settle] autoSwapCount increment degraded for %s: %v", job.RepositoryID, err)
		return
	}
	if count%AuditEveryNSwaps() != 0 {
		return
	}
	chapterCount, meta, docs, err := store.LoadPipelineScoreInputs(ctx, job.RepositoryID)
	if err != nil {
		log.Printf("[market-settle] re-audit inputs failed for %s: %v", job.RepositoryID, err)
		return
	}
	if total, _, _ := EvaluatePhysicalPipelineScore(chapterCount, meta, docs); total < QualityFloor() {
		if err := store.SetQualityHold(ctx, job.RepositoryID); err == nil {
			log.Printf("[market-settle] quality hold: pipeline %d < floor %d for %s", total, QualityFloor(), job.RepositoryID)
		}
	}
}
