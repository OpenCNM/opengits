package search

import (
	"context"
	"errors"
	"strings"

	"github.com/opengits/worker-sidecar/internal/platform/db"
)

var errNotExist = errors.New("not found")

type OGISChunkRow struct {
	ChunkID     string
	Heading     *string
	HeadingPath *string
	Content     string
	Title       *string
	Path        *string
	Order       *int32
}

type OGISRepoMeta struct {
	ID     string
	Owner  string
	Repo   string
	GitSha *string
}

type IndexStore interface {
	RepoMetaForIndex(ctx context.Context, repoId string) (*OGISRepoMeta, error)
	OGISChunkRowsForRepo(ctx context.Context, repoId string) ([]OGISChunkRow, error)
	ReposWithProcessedDocs(ctx context.Context) ([]OGISRepoMeta, error)
}

type SearchIndexStore = IndexStore

func (s *PgxStore) RepoMetaForIndex(ctx context.Context, repoId string) (*OGISRepoMeta, error) {
	m, err := db.New(s.pool).SearchRepoMetaForIndex(ctx, repoId)
	if err != nil {
		return nil, err
	}
	return &OGISRepoMeta{
		ID:    m.ID,
		Owner: m.Owner,
		Repo:  m.Repo,
		GitSha: func() *string {
			if m.GitSha.Valid {
				return &m.GitSha.String
			} else {
				return nil
			}
		}(),
	}, nil
}

func (s *PgxStore) OGISChunkRowsForRepo(ctx context.Context, repoId string) ([]OGISChunkRow, error) {
	rows, err := db.New(s.pool).SearchOGISChunkRowsForRepo(ctx, repoId)
	if err != nil {
		return nil, err
	}
	var out []OGISChunkRow
	for _, r := range rows {
		out = append(out, OGISChunkRow{
			ChunkID: r.ID,
			Heading: func() *string {
				if r.Heading.Valid {
					return &r.Heading.String
				} else {
					return nil
				}
			}(),
			HeadingPath: func() *string {
				if r.HeadingPath.Valid {
					return &r.HeadingPath.String
				} else {
					return nil
				}
			}(),
			Content: r.Content,
			Title: func() *string {
				if r.Title.Valid {
					return &r.Title.String
				} else {
					return nil
				}
			}(),
			Path: func() *string { p := r.Path; return &p }(),
			Order: func() *int32 {
				if r.Order.Valid {
					return &r.Order.Int32
				} else {
					return nil
				}
			}(),
		})
	}
	return out, nil
}

func (s *PgxStore) ReposWithProcessedDocs(ctx context.Context) ([]OGISRepoMeta, error) {
	rows, err := db.New(s.pool).SearchReposWithProcessedDocs(ctx)
	if err != nil {
		return nil, err
	}
	var out []OGISRepoMeta
	for _, m := range rows {
		out = append(out, OGISRepoMeta{
			ID:    m.ID,
			Owner: m.Owner,
			Repo:  m.Repo,
			GitSha: func() *string {
				if m.GitSha.Valid {
					return &m.GitSha.String
				} else {
					return nil
				}
			}(),
		})
	}
	return out, nil
}

func AssetKeyForIndex(owner, repo, gitSha string) string {
	normOwner := strings.ToLower(strings.TrimSpace(owner))
	normRepo := strings.ToLower(strings.TrimSpace(repo))
	normSha := strings.TrimSpace(gitSha)
	if normSha == "" {
		normSha = "head"
	}
	return "assets/" + normOwner + "/" + normRepo + "/search-index-" + normSha + ".bin"
}

func assetKeyForIndex(owner, repo, gitSha string) string {
	return AssetKeyForIndex(owner, repo, gitSha)
}
