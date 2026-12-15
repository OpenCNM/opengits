package mcp

import (
	"encoding/json"
	"hash/fnv"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengits/worker-sidecar/internal/platform/cache"
)

// ParsedRepoProfile caches frequently read fields of RepoRow.RepoProfile so hot MCP
// requests avoid re-unmarshaling large JSONB blobs into map[string]any on every call.
type ParsedRepoProfile struct {
	SourceType          string `json:"sourceType"`
	RepoType            string `json:"repoType"`
	OriginalURL         string `json:"originalUrl"`
	GitSha              string `json:"gitSha"`
	DisplayName         string `json:"displayName"`
	CustomDisplayName   string `json:"customDisplayName"`
	IngestMode          string `json:"ingestMode"`
	Summary             string `json:"summary"`
	Description         string `json:"description"`
	OneLiner            string `json:"oneLiner"`
	EditionLabel        string `json:"editionLabel"`
	TranscriptionModel  string `json:"transcriptionModel"`
	Model               string `json:"model"`
	EditionPreset       string `json:"editionPreset"`
	TranscriptionPreset string `json:"transcriptionPreset"`
	Language            string `json:"language"`
	TargetLanguage      string `json:"targetLanguage"`
	TranslatedFrom      string `json:"translatedFrom"`
	CodebaseProfile     struct {
		PrimaryLanguages []string `json:"primaryLanguages"`
		Framework        *string  `json:"framework"`
	} `json:"codebaseProfile"`
	CodeClustersRaw json.RawMessage `json:"codeClusters"`

	clustersOnce sync.Once
	clusters     []codeClusterRow
}

func (p *ParsedRepoProfile) CodeClusters() []codeClusterRow {
	if p == nil || len(p.CodeClustersRaw) == 0 {
		return nil
	}
	p.clustersOnce.Do(func() {
		var out []codeClusterRow
		if json.Unmarshal(p.CodeClustersRaw, &out) == nil {
			p.clusters = out
		}
	})
	return p.clusters
}

func (p *ParsedRepoProfile) StringField(key string) (string, bool) {
	if p == nil {
		return "", false
	}
	switch key {
	case "sourceType":
		return p.SourceType, true
	case "repoType":
		return p.RepoType, true
	case "originalUrl":
		return p.OriginalURL, true
	case "gitSha":
		return p.GitSha, true
	case "displayName":
		return p.DisplayName, true
	case "customDisplayName":
		return p.CustomDisplayName, true
	case "ingestMode":
		return p.IngestMode, true
	case "summary":
		return p.Summary, true
	case "description":
		return p.Description, true
	case "oneLiner":
		return p.OneLiner, true
	case "editionLabel":
		return p.EditionLabel, true
	case "transcriptionModel":
		return p.TranscriptionModel, true
	case "model":
		return p.Model, true
	case "editionPreset":
		return p.EditionPreset, true
	case "transcriptionPreset":
		return p.TranscriptionPreset, true
	case "language":
		return p.Language, true
	case "targetLanguage":
		return p.TargetLanguage, true
	case "translatedFrom":
		return p.TranslatedFrom, true
	default:
		return "", false
	}
}

// The key already carries the profile's updatedAt, so the TTL only bounds a writer that changes
// repoProfile without bumping it.
var parsedProfileCache = cache.New[*ParsedRepoProfile](512, 60*time.Second, nil)

func parseRepoProfileCached(repo RepoRow) *ParsedRepoProfile {
	if len(repo.RepoProfile) == 0 {
		return &ParsedRepoProfile{}
	}
	if repo.ID != "" {
		var sb strings.Builder
		sb.Grow(len(repo.ID) + 32)
		sb.WriteString(repo.ID)
		sb.WriteByte('|')
		sb.WriteString(strconv.Itoa(len(repo.RepoProfile)))
		sb.WriteByte('|')
		sb.WriteString(strconv.FormatInt(repo.UpdatedAt.UnixNano(), 36))
		key := sb.String()
		if cached, ok := parsedProfileCache.Lookup(key); ok && cached != nil {
			return cached
		}
		var parsed ParsedRepoProfile
		_ = json.Unmarshal(repo.RepoProfile, &parsed)
		parsedProfileCache.Put(key, &parsed)
		return &parsed
	}
	return parseRepoProfileBytes(repo.RepoProfile)
}

func parseRepoProfileBytes(raw json.RawMessage) *ParsedRepoProfile {
	if len(raw) == 0 {
		return &ParsedRepoProfile{}
	}
	h := fnv.New64a()
	_, _ = h.Write(raw)
	key := "raw|" + strconv.Itoa(len(raw)) + "|" + strconv.FormatUint(h.Sum64(), 36)
	if cached, ok := parsedProfileCache.Lookup(key); ok && cached != nil {
		return cached
	}
	var parsed ParsedRepoProfile
	_ = json.Unmarshal(raw, &parsed)
	parsedProfileCache.Put(key, &parsed)
	return &parsed
}
