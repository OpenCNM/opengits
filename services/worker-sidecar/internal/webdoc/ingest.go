package webdoc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/opengits/worker-sidecar/internal/chunker"
	"github.com/opengits/worker-sidecar/internal/concept"
)

type PersistHooks struct {
	PeekRepo func(ctx context.Context, owner, repo, branch, edition string) (wasExisting bool, oldSha *string, err error)
}

type RollbackParams struct {
	Owner             string
	Repo              string
	Branch            string
	Edition           string
	RepoID            string
	WasExisting       bool
	OldSha            *string
	NewSha            *string
	UpdateErrMsg      string
	FirstImportErrMsg string
}

type PersistenceTailParams struct {
	Store          IngestStore
	Emit           func(eventType string, payload map[string]any)
	Settle         func(ctx context.Context, jobID string, result SettleResult) error
	JobID          string
	RepoID         string
	Snapshot       IngestSnapshotParams
	Draft          OutlineDraft
	RequireOutline bool
	QueuedDocs     int
	Sha            string
	Rollback       RollbackParams
	LogTag         string
}

// PrepareWebDocKnowledge computes chunks, extracted concept manifest, and concise summary deterministically prior to DB writes.
func PrepareWebDocKnowledge(docPath, content string) ([]chunker.MarkdownChunk, concept.ExtractedManifestResult, string) {
	if strings.TrimSpace(content) == "" {
		return nil, concept.ExtractedManifestResult{}, ""
	}
	chunks := chunker.ChunkMarkdown(chunker.MarkdownChunkRequest{
		Content: content,
		DocPath: docPath,
	})
	manifest := concept.ExtractConceptManifest(content, docPath)
	summary := strings.TrimSpace(manifest.Summary)
	if summary == "" && len(manifest.Takeaways) > 0 {
		summary = strings.TrimSpace(strings.Join(manifest.Takeaways, " "))
	}
	return chunks, manifest, summary
}

// SyncDirectDocKnowledgeGraph chunks processed/direct content and persists concept metadata in one shared helper.
func SyncDirectDocKnowledgeGraph(ctx context.Context, store any, repoID, docID, docPath, content string) error {
	if docID == "" || strings.TrimSpace(content) == "" {
		return nil
	}
	if cr, ok := store.(interface {
		ReplaceDocumentChunks(ctx context.Context, documentId string, chunks []chunker.MarkdownChunk, opts ReplaceChunksOpts) (int, error)
	}); ok {
		chunks := chunker.ChunkMarkdown(chunker.MarkdownChunkRequest{
			Content: content,
			DocPath: docPath,
		})
		if len(chunks) > 0 {
			if _, err := cr.ReplaceDocumentChunks(ctx, docID, chunks, ReplaceChunksOpts{
				DocPath:       docPath,
				BlueprintRole: chunker.DeriveDocumentRole(content),
			}); err != nil {
				return fmt.Errorf("replace document chunks for %s: %w", docPath, err)
			}
		}
	}
	if ms, ok := store.(interface {
		StoreDocumentMetadata(ctx context.Context, repositoryId, docId, docPath, content string, manifest concept.ExtractedManifestResult, summary string) error
	}); ok {
		manifest := concept.ExtractConceptManifest(content, docPath)
		summary := strings.TrimSpace(manifest.Summary)
		if summary == "" && len(manifest.Takeaways) > 0 {
			summary = strings.TrimSpace(strings.Join(manifest.Takeaways, " "))
		}
		if err := ms.StoreDocumentMetadata(ctx, repoID, docID, docPath, content, manifest, summary); err != nil {
			return fmt.Errorf("store document metadata for %s: %w", docPath, err)
		}
	}
	return nil
}

// RollbackIngest compensates failed writes via CAS gitSha restore on existing repos or row deletion on first imports.
func RollbackIngest(ctx context.Context, store any, emit func(string, map[string]any), p RollbackParams) {
	if p.WasExisting {
		if p.RepoID != "" {
			if restorer, ok := store.(interface {
				RestoreRepositoryGitSha(ctx context.Context, repoId string, restoreSha, expectSha *string) (int64, error)
			}); ok {
				if n, err := restorer.RestoreRepositoryGitSha(ctx, p.RepoID, p.OldSha, p.NewSha); err != nil {
					log.Printf("[ingest-rollback] restore gitSha failed for %s/%s: %v", p.Owner, p.Repo, err)
				} else if n == 0 {
					log.Printf("[ingest-rollback] restore gitSha CAS miss for %s/%s (concurrent job advanced sha, skip rollback)", p.Owner, p.Repo)
				}
			}
		}
		if emit != nil && p.UpdateErrMsg != "" {
			emit("error", map[string]any{"message": p.UpdateErrMsg})
		}
		return
	}
	if p.RepoID != "" {
		if deleter, ok := store.(interface {
			DeleteRepositoryRow(ctx context.Context, owner, repo, branch, edition string) (int64, error)
		}); ok {
			if n, err := deleter.DeleteRepositoryRow(ctx, strings.ToLower(p.Owner), strings.ToLower(p.Repo), p.Branch, p.Edition); err != nil {
				log.Printf("[ingest-rollback] first-import rollback failed for %s/%s: %v", p.Owner, p.Repo, err)
			} else if n > 0 {
				log.Printf("[ingest-rollback] first-import rolled back %d repository row(s) for %s/%s", n, p.Owner, p.Repo)
			}
		}
	}
	if emit != nil && p.FirstImportErrMsg != "" {
		emit("error", map[string]any{"message": p.FirstImportErrMsg})
	}
}

// CommitPersistenceTail executes the unified Fail-Closed tail (snapshot, active outline, settle) and rolls back on failure.
func CommitPersistenceTail(ctx context.Context, p PersistenceTailParams) IngestOutcome {
	tag := p.LogTag
	if tag == "" {
		tag = "[ingest-tail]"
	}
	if _, err := p.Store.RegisterImportSnapshot(ctx, p.Snapshot); err != nil {
		log.Printf("%s register snapshot failed for %s/%s: %v", tag, p.Snapshot.Owner, p.Snapshot.Repo, err)
		RollbackIngest(ctx, p.Store, p.Emit, p.Rollback)
		return IngestFallback
	}

	if p.RequireOutline || len(p.Draft.Chapters) > 0 {
		outlineId, err := p.Store.StoreOutlineDraft(ctx, p.RepoID, p.Draft, true)
		if err != nil {
			log.Printf("%s store outline draft failed for %s/%s (%s): %v", tag, p.Snapshot.Owner, p.Snapshot.Repo, p.RepoID, err)
			RollbackIngest(ctx, p.Store, p.Emit, p.Rollback)
			return IngestFallback
		}
		log.Printf("%s active outline stored %s (parts=%d, chapters=%d)",
			tag, outlineId, len(p.Draft.Parts), len(p.Draft.Chapters))
	}

	if p.Settle != nil {
		if err := p.Settle(ctx, p.JobID, SettleResult{
			RepositoryID:         p.RepoID,
			QueuedDocumentsCount: p.QueuedDocs,
			GitSha:               p.Sha,
		}); err != nil {
			log.Printf("%s settle failed for job %s: %v", tag, p.JobID, err)
			RollbackIngest(ctx, p.Store, p.Emit, p.Rollback)
			return IngestFallback
		}
	}

	return IngestDone
}

type ingestProgressReporter struct {
	store       IngestStore
	jobID       string
	interval    time.Duration
	mu          sync.Mutex
	lastUpdate  time.Time
	maxProgress int
}

func newIngestProgressReporter(store IngestStore, jobID string, interval time.Duration) *ingestProgressReporter {
	if interval <= 0 {
		interval = 3 * time.Second
	}
	return &ingestProgressReporter{
		store:    store,
		jobID:    jobID,
		interval: interval,
	}
}

func (r *ingestProgressReporter) Report(ctx context.Context, step string, progress int, force bool) {
	if r == nil || r.store == nil || r.jobID == "" {
		return
	}
	r.mu.Lock()
	now := time.Now()
	if !force && now.Sub(r.lastUpdate) < r.interval {
		r.mu.Unlock()
		return
	}
	if progress < r.maxProgress {
		progress = r.maxProgress
	} else {
		r.maxProgress = progress
	}
	r.lastUpdate = now
	r.mu.Unlock()

	_ = r.store.UpdateImportJobProgress(ctx, r.jobID, step, progress)
}

func RunIngest(
	ctx context.Context,
	deps IngestDeps,
	job IngestJob,
	opts IngestOptions,
) IngestOutcome {
	return RunIngestWithHooks(ctx, deps, job, opts, PersistHooks{})
}

func RunIngestWithHooks(
	ctx context.Context,
	deps IngestDeps,
	job IngestJob,
	opts IngestOptions,
	hooks PersistHooks,
) IngestOutcome {
	reporter := newIngestProgressReporter(deps.Store, job.ID, 3*time.Second)
	reporter.Report(ctx, "[1/3] 解析文档站点目标地址...", 15, true)
	targetUrl := opts.URL
	if targetUrl == "" {
		log.Printf("[webdoc-ingest] web doc target url empty for %s, fail-closed", job.ID)
		if deps.Emit != nil {
			deps.Emit("error", map[string]any{"message": "网页文档抓取失败：目标 URL 为空"})
		}
		return IngestFallback
	}

	if deps.Emit != nil {
		deps.Emit("log", map[string]any{"message": fmt.Sprintf("[1/3] 解析文档站点目标地址: %s...", targetUrl)})
	}

	maxPages := opts.MaxPages
	if maxPages <= 0 {
		maxPages = DefaultMaxPages()
	}

	userId := job.UserID

	var docs []FirecrawlDoc
	engineUsed := "fast-path"

	synthesizeOpenApiDocs := func(spec *OpenApiSpecInfo) []FirecrawlDoc {
		docTitle := spec.Title
		if docTitle == "" {
			docTitle = "API Reference"
		}
		return []FirecrawlDoc{
			{
				Path:        "index.md",
				Title:       docTitle,
				Markdown:    fmt.Sprintf("# %s\n\nOpenAPI %s 规范驱动的 API 交互文档与 MCP 接口。", docTitle, spec.Version),
				URL:         targetUrl,
				ContentHash: fmt.Sprintf("%x", sha256.Sum256([]byte(spec.Version+spec.Title))),
			},
		}
	}

	var topologyDecision *SiteTopologyDecision
	var seedHtml string
	var seedScan *FastPathScanResult
	var landingTopo *LandingTopology

	extractSeedHTML := func(scan *FastPathScanResult) string {
		if scan == nil {
			return ""
		}
		if scan.RawHTML != "" {
			return scan.RawHTML
		}
		if scan.Document != nil {
			if rawHtml, ok := scan.Document.Metadata["html"].(string); ok {
				return rawHtml
			}
			if rawHtml, ok := scan.Document.Metadata["rawHtml"].(string); ok {
				return rawHtml
			}
		}
		return ""
	}

	if cached := seedTopoCache.Get(targetUrl); cached != nil && cached.seedScan != nil && cached.seedScan.Document != nil {
		seedScan = cached.seedScan
		seedHtml = extractSeedHTML(seedScan)
		landingTopo = cached.landingTopo
		topologyDecision = cached.decision
		if deps.Emit != nil {
			deps.Emit("log", map[string]any{
				"message": "⚡ 复用确认页探路结果与拓扑裁决，跳过二次首包下载",
			})
		}
	} else if scan, err := ScanFastPathPage(ctx, targetUrl, 0); err == nil && scan != nil && scan.Document != nil {
		seedScan = scan
		seedHtml = extractSeedHTML(scan)
	}

	explicitScope := opts.ScopeMode != ""
	var uidPtr *string
	if userId != "" {
		uidPtr = &userId
	}
	if landingTopo == nil && seedHtml != "" {
		landingTopo = ExtractLandingTopology(seedHtml, targetUrl)
	}
	if landingTopo != nil {
		if !explicitScope {
			if topologyDecision == nil {
				topologyDecision = ResolveSiteTopologyIntent(ctx, deps.LLM, landingTopo, uidPtr)
			}
			if deps.Emit != nil && topologyDecision != nil && (topologyDecision.PrimaryDocPrefix != "/" || len(topologyDecision.ExcludePrefixes) > 0 || len(topologyDecision.ModuleTabs) > 0) {
				deps.Emit("log", map[string]any{
					"message": fmt.Sprintf("🧭 识别站点拓扑: 锁定根作用域 %s (拦截 %d 个无关前缀, 发现 %d 个导航 Tab)",
						topologyDecision.PrimaryDocPrefix, len(topologyDecision.ExcludePrefixes), len(topologyDecision.ModuleTabs)),
				})
			}
		} else {
			if topologyDecision == nil && len(landingTopo.SidebarSections) == 0 {
				topologyDecision = ResolveSiteTopologyIntent(ctx, deps.LLM, landingTopo, uidPtr)
			}
			if deps.Emit != nil {
				deps.Emit("log", map[string]any{
					"message": fmt.Sprintf("🎯 应用确认页显式作用域 (mode=%s, primary=%s, %d 个允许前缀)，跳过作用域覆盖",
						opts.ScopeMode, opts.PrimaryDocPrefix, len(opts.AllowedPrefixes)),
				})
			}
		}
		if topologyDecision != nil && len(topologyDecision.ResolvedSidebarSections) > 0 {
			landingTopo.SidebarSections = topologyDecision.ResolvedSidebarSections
			if seedScan != nil {
				scanCp := *seedScan
				scanCp.SidebarSections = topologyDecision.ResolvedSidebarSections
				seedScan = &scanCp
			}
		}
	}

	crawlOpts := CrawlOptions{
		MaxPages: maxPages,
		Emit:     deps.Emit,
		SeedScan: seedScan,
	}
	if topologyDecision != nil {
		crawlOpts.PrimaryDocPrefix = topologyDecision.PrimaryDocPrefix
		crawlOpts.ExcludePrefixes = topologyDecision.ExcludePrefixes
		if len(topologyDecision.SidebarAnchorHrefs) > 0 {
			crawlOpts.SidebarHints = &SidebarTrackHints{
				AnchorHrefs: topologyDecision.SidebarAnchorHrefs,
			}
		}
	}
	if opts.PrimaryDocPrefix != "" {
		crawlOpts.PrimaryDocPrefix = opts.PrimaryDocPrefix
	}
	if len(opts.AllowedPrefixes) > 0 {
		crawlOpts.AllowedPrefixes = opts.AllowedPrefixes
	}

	if crawlOpts.PrimaryDocPrefix == "" && len(crawlOpts.AllowedPrefixes) == 0 {
		natural := DeriveNaturalPrefix(targetUrl)
		if natural != "" && natural != "/" {
			crawlOpts.PrimaryDocPrefix = natural
		}
	}

	effectiveAllows := EffectiveAllowedPrefixes(crawlOpts.PrimaryDocPrefix, crawlOpts.AllowedPrefixes)

	var crawledNavOrder []string
	var crawlTelemetry ContentLiftTelemetry
	if fastResult := FastPathCrawlWithOptions(ctx, targetUrl, crawlOpts); len(fastResult.Docs) > 0 {
		docs = fastResult.Docs
		crawledNavOrder = fastResult.NavOrderURL
		crawlTelemetry.Merge(fastResult.Telemetry)
		if len(fastResult.SidebarSections) > 0 {
			if landingTopo == nil {
				landingTopo = &LandingTopology{EntryURL: targetUrl, SiteTitle: opts.Name}
			}
			landingTopo.SidebarSections = MergeSidebarSections(landingTopo.SidebarSections, fastResult.SidebarSections)
		}
	} else if deps.Firecrawl != nil {
		engineUsed = "firecrawl"
		if deps.Emit != nil {
			deps.Emit("log", map[string]any{"message": "[2/3] 静态解析未命中，切换 Firecrawl 深度渲染引擎抓取..."})
		}
		var crawlFilters *CrawlFilters
		includePaths := make([]string, 0, len(effectiveAllows))
		for _, allow := range effectiveAllows {
			if allow != "/" {
				includePaths = append(includePaths, allow+".*")
			}
		}

		excludePaths := make([]string, 0, len(crawlOpts.ExcludePrefixes)+2)
		excludePaths = append(excludePaths, ".*/(?:page|p)/\\d+.*", ".*[?&](?:page|p|pg)=\\d+.*")
		for _, ex := range crawlOpts.ExcludePrefixes {
			if ex != "" && ex != "/" {
				excludePaths = append(excludePaths, ex+".*")
			}
		}

		if len(includePaths) > 0 || len(excludePaths) > 0 {
			crawlFilters = &CrawlFilters{
				IncludePaths: includePaths,
				ExcludePaths: excludePaths,
			}
		}
		var err error
		if maxPages == 1 {
			var single *FirecrawlDoc
			single, err = deps.Firecrawl.ScrapeUrl(ctx, targetUrl)
			if err == nil && single != nil {
				docs = []FirecrawlDoc{*single}
			}
		} else {
			docs, err = deps.Firecrawl.Crawl(ctx, targetUrl, maxPages, crawlFilters)
		}
		if err != nil || len(docs) == 0 {
			if spec := DetectOpenApiSpec(ctx, targetUrl, ""); spec != nil {
				docs = synthesizeOpenApiDocs(spec)
				engineUsed = "openapi-spec"
			} else {
				log.Printf("[webdoc-ingest] fastpath and firecrawl both failed for %s (%s): %v, fail-closed", job.ID, targetUrl, err)
				errMsg := "网页文档抓取失败"
				if err != nil {
					errMsg = fmt.Sprintf("网页文档抓取失败：%v", err)
				} else {
					errMsg = "网页文档抓取失败：未检索到有效文档"
				}
				if deps.Emit != nil {
					deps.Emit("error", map[string]any{"message": errMsg})
				}
				return IngestFallback
			}
		} else {
			for _, d := range docs {
				if d.Telemetry != nil {
					crawlTelemetry.Merge(*d.Telemetry)
				} else {
					crawlTelemetry.PagesScanned++
				}
			}
		}
	} else {
		if spec := DetectOpenApiSpec(ctx, targetUrl, ""); spec != nil {
			docs = synthesizeOpenApiDocs(spec)
			engineUsed = "openapi-spec"
		} else {
			log.Printf("[webdoc-ingest] fastpath returned 0 docs and firecrawl is unconfigured for %s (%s), fail-closed", job.ID, targetUrl)
			if deps.Emit != nil {
				deps.Emit("error", map[string]any{"message": "网页文档抓取失败：FastPath 未发现有效页面且 Firecrawl 抓取服务未配置"})
			}
			return IngestFallback
		}
	}
	reporter.Report(ctx, fmt.Sprintf("[2/3] 抓取网页文档内容完成 (%s, 共 %d 页)...", engineUsed, len(docs)), 50, true)
	if deps.Emit != nil {
		deps.Emit("log", map[string]any{
			"message": fmt.Sprintf("[2/3] 抓取网页文档内容完成 (%s 引擎, 共 %d 页)", engineUsed, len(docs)),
		})
	}

	if deps.LLM != nil && len(docs) >= 8 {
		if landingTopo == nil {
			landingTopo = &LandingTopology{EntryURL: targetUrl, SiteTitle: opts.Name}
		}
		if len(landingTopo.SidebarSections) == 0 {
			flatItems := make([]WebDocNavItem, 0, len(docs))
			for i, d := range docs {
				href := d.URL
				if u, err := url.Parse(d.URL); err == nil && u.Path != "" {
					href = u.Path
				}
				if href == "" {
					href = "/" + strings.TrimSuffix(strings.TrimPrefix(d.Path, "/"), ".md")
				}
				title := d.Title
				if title == "" {
					title = docFallbackTitle(d.Path)
				}
				flatItems = append(flatItems, WebDocNavItem{
					Title: title,
					Href:  href,
					Order: i + 1,
				})
			}
			landingTopo.SidebarSections = []WebDocSection{{
				Title: landingTopo.SiteTitle,
				Order: 1,
				Items: flatItems,
			}}
		}
		if len(landingTopo.SidebarSections) <= 1 {
			var uidPtr *string
			if userId != "" {
				uidPtr = &userId
			}
			landingTopo.SidebarSections = SynthesizeWebDocBlueprint(ctx, deps.LLM, landingTopo, uidPtr)
		}
	}

	if (crawlTelemetry.CardGateFailures+crawlTelemetry.AnchorDegradations) >= containerProbeMinDegradations && deps.LLM != nil {
		rawHTMLs := collectRawHTMLSamples(docs, 12)
		skeletons := ExtractDegradedContainerSkeletons(rawHTMLs, containerProbeMaxSkeletons)
		if len(skeletons) > 0 {
			var uidPtr *string
			if userId != "" {
				uidPtr = &userId
			}
			degradedTotal := crawlTelemetry.CardGateFailures + crawlTelemetry.AnchorDegradations
			rules := ProbeSiteContainerMappings(ctx, deps.LLM, targetUrl, skeletons, degradedTotal, uidPtr)
			if len(rules) > 0 {
				var applied int
				docs, applied = ApplySiteContainerRulesToDocs(docs, rules)
				crawlTelemetry.ProbedRulesApplied += applied
			}
		}
	}

	if deps.Emit != nil {
		deps.Emit("log", map[string]any{
			"message": "[3/3] 正在持久化同源图片资产与样式...",
		})
	}
	docs = PersistSameOriginImages(ctx, strings.ToLower(job.Owner), strings.ToLower(job.Repo), docs, targetUrl)

	var sb strings.Builder
	for i, d := range docs {
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(d.Path)
		sb.WriteByte(':')
		sb.WriteString(d.ContentHash)
	}
	h := sha256.Sum256([]byte(sb.String()))
	sha := hex.EncodeToString(h[:])

	branch := opts.Branch
	if branch == "" {
		branch = job.Branch
	}
	edition := opts.Edition
	category := opts.Category
	if category == "" {
		category = "Web Docs"
	}
	tags := opts.Tags
	if tags == nil {
		tags = []string{}
	}

	if seedHtml == "" && len(docs) > 0 {
		if rawHtml, ok := docs[0].Metadata["html"].(string); ok {
			seedHtml = rawHtml
		} else if rawHtml, ok := docs[0].Metadata["rawHtml"].(string); ok {
			seedHtml = rawHtml
		}
	}
	if landingTopo == nil && seedHtml != "" {
		landingTopo = ExtractLandingTopology(seedHtml, targetUrl)
		var uidPtr *string
		if userId != "" {
			uidPtr = &userId
		}
		if topologyDecision == nil {
			topologyDecision = ResolveSiteTopologyIntent(ctx, deps.LLM, landingTopo, uidPtr)
		}
		if landingTopo != nil && len(landingTopo.SidebarSections) <= 1 && deps.LLM != nil {
			landingTopo.SidebarSections = SynthesizeWebDocBlueprint(ctx, deps.LLM, landingTopo, uidPtr)
		}
	}
	openApiSpec := DetectOpenApiSpec(ctx, targetUrl, seedHtml)
	if openApiSpec != nil {
		if deps.Emit != nil {
			deps.Emit("log", map[string]any{
				"message": fmt.Sprintf("🎯 成功嗅探到 OpenAPI 规范 (%s: %s)，开启 1:1 API Reference 与 MCP 增强", openApiSpec.Version, openApiSpec.Title),
			})
		}
		hasApiDoc := false
		for _, d := range docs {
			lp := strings.ToLower(d.Path)
			if strings.Contains(lp, "api-reference") || strings.Contains(lp, "openapi") || lp == "api.md" {
				hasApiDoc = true
				break
			}
		}
		if !hasApiDoc && len(docs) > 1 {
			apiTitle := "API Reference"
			if openApiSpec.Title != "" {
				apiTitle = openApiSpec.Title + " API"
			}
			docs = append(docs, FirecrawlDoc{
				Path:        "api-reference.md",
				Title:       apiTitle,
				Markdown:    fmt.Sprintf("# %s\n\nOpenAPI %s 交互式接口文档与调用视窗。", apiTitle, openApiSpec.Version),
				URL:         openApiSpec.SpecURL,
				ContentHash: fmt.Sprintf("%x", sha256.Sum256([]byte("api-reference:"+openApiSpec.Version))),
			})
		}
	}

	if deps.Emit != nil {
		deps.Emit("log", map[string]any{
			"message": "[3/3] 构建文档大纲导航树与知识目录...",
		})
	}
	var navJSON []byte = []byte("[]")
	if deps.BuildNavTree != nil {
		nodes := make([]GitNode, len(docs))
		for i, d := range docs {
			nodes[i] = GitNode{Path: d.Path, Type: "blob"}
		}
		navJSON = deps.BuildNavTree(nodes, job.Owner, job.Repo, maxPages)
		if len(navJSON) == 0 {
			navJSON = []byte("[]")
		}
	}

	siteTitle := strings.TrimSpace(stripInvisibleFormatRunes(opts.Name))
	if siteTitle == "" && seedHtml != "" {
		siteTitle = ExtractWebSiteBrandFromHTML(seedHtml, targetUrl)
	}
	if siteTitle == "" && len(docs) > 0 && docs[0].Metadata != nil {
		if raw, ok := docs[0].Metadata["html"].(string); ok && raw != "" {
			siteTitle = ExtractWebSiteBrandFromHTML(raw, targetUrl)
		} else if raw, ok := docs[0].Metadata["rawHtml"].(string); ok && raw != "" {
			siteTitle = ExtractWebSiteBrandFromHTML(raw, targetUrl)
		}
	}
	if siteTitle == "" && len(docs) > 0 && docs[0].Title != "" {
		if brand := extractBrandFromTitleTag(docs[0].Title); brand != "" {
			siteTitle = brand
		}
	}
	if siteTitle == "" || IsGenericWebDocTitle(siteTitle) || IsPageSlugWebDocTitle(siteTitle, targetUrl) {
		siteTitle = CleanHostFromURL(targetUrl)
	}
	if siteTitle == "" {
		siteTitle = job.Repo
	}

	siteDescription := ""
	if seedHtml != "" {
		siteDescription = ExtractWebSiteDescriptionFromHTML(seedHtml)
	}
	if siteDescription == "" && len(docs) > 0 && docs[0].Metadata != nil {
		if raw, ok := docs[0].Metadata["html"].(string); ok && raw != "" {
			siteDescription = ExtractWebSiteDescriptionFromHTML(raw)
		} else if raw, ok := docs[0].Metadata["rawHtml"].(string); ok && raw != "" {
			siteDescription = ExtractWebSiteDescriptionFromHTML(raw)
		}
	}

	profileMap := map[string]any{
		"sourceType":  "web",
		"originalUrl": targetUrl,
		"siteTitle":   siteTitle,
		"engineUsed":  engineUsed,
		"pageCount":   len(docs),
	}
	if siteDescription != "" {
		profileMap["description"] = siteDescription
	}
	if crawlOpts.PrimaryDocPrefix != "" {
		profileMap["primaryDocPrefix"] = crawlOpts.PrimaryDocPrefix
	}
	if len(effectiveAllows) > 0 {
		profileMap["allowedPrefixes"] = effectiveAllows
	}
	if len(crawlOpts.ExcludePrefixes) > 0 {
		profileMap["excludePrefixes"] = crawlOpts.ExcludePrefixes
	}
	if len(opts.ModuleTabs) > 0 {
		profileMap["moduleTabs"] = opts.ModuleTabs
	} else if topologyDecision != nil && len(topologyDecision.ModuleTabs) > 0 {
		profileMap["moduleTabs"] = topologyDecision.ModuleTabs
	}
	if topologyDecision != nil && topologyDecision.ApiReferenceURL != "" {
		profileMap["apiReferenceUrl"] = topologyDecision.ApiReferenceURL
	}
	if openApiSpec != nil {
		profileMap["hasOpenApi"] = true
		profileMap["openApiTitle"] = openApiSpec.Title
		profileMap["openApiUrl"] = openApiSpec.SpecURL
	}
	navOrder := make([]string, 0, len(crawledNavOrder)+len(docs))
	navSeen := make(map[string]bool, len(crawledNavOrder)+len(docs))
	for _, u := range crawledNavOrder {
		if u != "" && !navSeen[u] {
			navSeen[u] = true
			navOrder = append(navOrder, u)
		}
	}
	for _, d := range docs {
		if d.URL != "" && !navSeen[d.URL] {
			navSeen[d.URL] = true
			navOrder = append(navOrder, d.URL)
		}
	}
	profileMap["navOrderUrls"] = navOrder

	sanitized := make([]string, len(docs))
	if len(docs) > 0 {
		rewriteCounts := make([]int, len(docs))
		g, _ := errgroup.WithContext(ctx)
		g.SetLimit(4)
		for i := range docs {
			i := i
			g.Go(func() error {
				sanitized[i], rewriteCounts[i] = SanitizeMarkdownWithStats(docs[i].Path, docs[i].Markdown)
				return nil
			})
		}
		_ = g.Wait()
		for _, c := range rewriteCounts {
			crawlTelemetry.GoldmarkLinkRewrites += c
		}
	}
	if crawlTelemetry.PagesScanned > 0 || crawlTelemetry.GoldmarkLinkRewrites > 0 || crawlTelemetry.ProbedRulesApplied > 0 {
		log.Printf("[webdoc-ingest] content lift telemetry for %s/%s: pages=%d cards=%d callouts=%d codeGroups=%d accordions=%d steps=%d gateFailures=%d anchorDegrads=%d goldmarkRewrites=%d svgsStripped=%d svgsAssetized=%d probedRules=%d",
			job.Owner, job.Repo,
			crawlTelemetry.PagesScanned, crawlTelemetry.CardsLifted, crawlTelemetry.CalloutsLifted,
			crawlTelemetry.CodeGroupsLifted, crawlTelemetry.AccordionsLifted, crawlTelemetry.StepsLifted,
			crawlTelemetry.CardGateFailures, crawlTelemetry.AnchorDegradations, crawlTelemetry.GoldmarkLinkRewrites,
			crawlTelemetry.SvgsStripped, crawlTelemetry.SvgsAssetized, crawlTelemetry.ProbedRulesApplied)
	}

	profileJSON, err := json.Marshal(profileMap)
	if err != nil {
		profileJSON = []byte("{}")
	}

	shaPtr := &sha
	normOwner := strings.ToLower(job.Owner)
	normRepo := strings.ToLower(job.Repo)

	var wasExisting bool
	var oldSha *string
	if hooks.PeekRepo != nil {
		var peekErr error
		wasExisting, oldSha, peekErr = hooks.PeekRepo(ctx, normOwner, normRepo, branch, edition)
		if peekErr != nil {
			log.Printf("[webdoc-ingest] peek repository failed for %s/%s: %v", job.Owner, job.Repo, peekErr)
			if deps.Emit != nil {
				deps.Emit("error", map[string]any{"message": fmt.Sprintf("读取仓库元状态失败：%v", peekErr)})
			}
			return IngestFallback
		}
	} else if peeker, ok := deps.Store.(interface {
		PeekRepoState(ctx context.Context, owner, repo, branch, edition string) (bool, *string, error)
	}); ok {
		var peekErr error
		wasExisting, oldSha, peekErr = peeker.PeekRepoState(ctx, normOwner, normRepo, branch, edition)
		if peekErr != nil {
			log.Printf("[webdoc-ingest] peek repository failed for %s/%s: %v", job.Owner, job.Repo, peekErr)
			if deps.Emit != nil {
				deps.Emit("error", map[string]any{"message": fmt.Sprintf("读取仓库元状态失败：%v", peekErr)})
			}
			return IngestFallback
		}
	}

	draft := HydrateWebDocOutline(landingTopo, docs, targetUrl)
	docOwnerId := DocOwnerIdFor(opts.IsPublic, userId)
	rbParams := RollbackParams{
		Owner:             normOwner,
		Repo:              normRepo,
		Branch:            branch,
		Edition:           edition,
		WasExisting:       wasExisting,
		OldSha:            oldSha,
		NewSha:            shaPtr,
		UpdateErrMsg:      "更新导入在结算阶段失败，内容可能处于新旧混合状态；gitSha 已回滚，重试导入即可自愈",
		FirstImportErrMsg: "网页文档入库持久化失败，已回滚首次导入仓库记录，请重试",
	}

	var repoId string
	if atomicStore, ok := deps.Store.(WebIngestAtomicStore); ok {
		reporter.Report(ctx, "[3/3] 正在持久化文档与大纲...", 80, true)
		if deps.Emit != nil {
			deps.Emit("log", map[string]any{
				"message": fmt.Sprintf("[3/3] 正在清洗正文并持久化到课程树 (共 %d 篇)...", len(docs)),
			})
		}
		preparedDocs := make([]WebIngestPreparedDoc, len(docs))
		if len(docs) > 0 {
			prepGroup, _ := errgroup.WithContext(ctx)
			prepGroup.SetLimit(4)
			for i, d := range docs {
				i, d := i, d
				prepGroup.Go(func() error {
					updateTitle := d.Title
					if updateTitle == "" {
						updateTitle = docFallbackTitle(d.Path)
					}
					chunks, manifest, summary := PrepareWebDocKnowledge(d.Path, sanitized[i])
					preparedDocs[i] = WebIngestPreparedDoc{
						Args: IngestDocParams{
							Path:        d.Path,
							OwnerUserId: docOwnerId,
							Title:       d.Title,
							Content:     sanitized[i],
							Lang:        opts.TargetLanguage,
							Status:      "PROCESSED",
							HasUpdate:   true,
							UpdateTitle: updateTitle,
						},
						Chunks:   chunks,
						Manifest: manifest,
						Summary:  summary,
					}
					return nil
				})
			}
			_ = prepGroup.Wait()
		}

		committedRepoID, txErr := atomicStore.CommitWebIngestTx(ctx, CommitWebIngestTxParams{
			Repo: IngestRepoParams{
				Owner:       normOwner,
				Repo:        normRepo,
				Branch:      branch,
				Edition:     edition,
				IsPublic:    opts.IsPublic,
				Category:    category,
				Tags:        tags,
				GitSha:      shaPtr,
				NavTreeJSON: navJSON,
				ProfileJSON: profileJSON,
			},
			Docs: preparedDocs,
			Snapshot: IngestSnapshotParams{
				UserId:     userId,
				Owner:      normOwner,
				Repo:       normRepo,
				Branch:     branch,
				Sha:        sha,
				DocOwnerId: docOwnerId,
			},
			Draft: draft,
		})
		if txErr != nil {
			log.Printf("[webdoc-ingest] atomic commit failed for %s/%s: %v", job.Owner, job.Repo, txErr)
			if deps.Emit != nil {
				errMsg := rbParams.FirstImportErrMsg
				if wasExisting {
					errMsg = rbParams.UpdateErrMsg
				}
				deps.Emit("error", map[string]any{"message": errMsg})
			}
			return IngestFallback
		}
		repoId = committedRepoID
		rbParams.RepoID = repoId

		if deps.Settle != nil {
			if err := deps.Settle(ctx, job.ID, SettleResult{
				RepositoryID:         repoId,
				QueuedDocumentsCount: len(docs),
				GitSha:               sha,
			}); err != nil {
				log.Printf("[webdoc-ingest] settle failed for job %s: %v", job.ID, err)
				RollbackIngest(ctx, deps.Store, deps.Emit, rbParams)
				return IngestFallback
			}
		}
	} else {
		var err error
		repoId, err = deps.Store.UpsertRepositoryRow(ctx, IngestRepoParams{
			Owner:       normOwner,
			Repo:        normRepo,
			Branch:      branch,
			Edition:     edition,
			IsPublic:    opts.IsPublic,
			Category:    category,
			Tags:        tags,
			GitSha:      shaPtr,
			NavTreeJSON: navJSON,
			ProfileJSON: profileJSON,
		})
		if err != nil {
			log.Printf("[webdoc-ingest] upsert repository row failed for %s: %v", job.ID, err)
			return IngestFallback
		}
		rbParams.RepoID = repoId

		reporter.Report(ctx, "[3/3] 正在持久化文档与大纲...", 80, true)
		if deps.Emit != nil {
			deps.Emit("log", map[string]any{
				"message": fmt.Sprintf("[3/3] 正在清洗正文并持久化到课程树 (共 %d 篇)...", len(docs)),
			})
		}
		type persistedWebDoc struct {
			id      string
			path    string
			content string
		}
		persistedDocs := make([]persistedWebDoc, 0, len(docs))
		for i, d := range docs {
			updateTitle := d.Title
			if updateTitle == "" {
				updateTitle = docFallbackTitle(d.Path)
			}
			docID, err := deps.Store.UpsertOwnedDocument(ctx, IngestDocParams{
				RepositoryId: repoId,
				Path:         d.Path,
				OwnerUserId:  docOwnerId,
				Title:        d.Title,
				Content:      sanitized[i],
				Lang:         opts.TargetLanguage,
				Status:       "PROCESSED",
				HasUpdate:    true,
				UpdateTitle:  updateTitle,
			})
			if err != nil {
				log.Printf("[webdoc-ingest] upsert document failed for %s: %v", d.Path, err)
				RollbackIngest(ctx, deps.Store, deps.Emit, rbParams)
				return IngestFallback
			}
			persistedDocs = append(persistedDocs, persistedWebDoc{id: docID, path: d.Path, content: sanitized[i]})
			if deps.Emit != nil && (i == 0 || (i+1)%5 == 0 || i+1 == len(docs)) {
				title := d.Title
				if title == "" {
					title = d.Path
				}
				deps.Emit("log", map[string]any{
					"message": fmt.Sprintf("[3/3] 文档已入库 (%d/%d): %s", i+1, len(docs), title),
				})
			}
		}

		if len(persistedDocs) > 0 {
			kgGroup, kgCtx := errgroup.WithContext(ctx)
			kgGroup.SetLimit(4)
			for _, pd := range persistedDocs {
				pd := pd
				kgGroup.Go(func() error {
					return SyncDirectDocKnowledgeGraph(kgCtx, deps.Store, repoId, pd.id, pd.path, pd.content)
				})
			}
			if err := kgGroup.Wait(); err != nil {
				log.Printf("[webdoc-ingest] knowledge graph sync failed for %s/%s: %v", job.Owner, job.Repo, err)
				RollbackIngest(ctx, deps.Store, deps.Emit, rbParams)
				return IngestFallback
			}
		}

		if outcome := CommitPersistenceTail(ctx, PersistenceTailParams{
			Store: deps.Store,
			Emit:  deps.Emit,
			Settle: deps.Settle,
			JobID: job.ID,
			RepoID: repoId,
			Snapshot: IngestSnapshotParams{
				UserId:       userId,
				RepositoryId: repoId,
				Owner:        normOwner,
				Repo:         normRepo,
				Branch:       branch,
				Sha:          sha,
				DocOwnerId:   docOwnerId,
			},
			Draft:          draft,
			RequireOutline: len(draft.Chapters) > 0,
			QueuedDocs:     len(docs),
			Sha:            sha,
			Rollback:       rbParams,
			LogTag:         "[webdoc-ingest]",
		}); outcome != IngestDone {
			return outcome
		}
	}

	if deps.Emit != nil {
		deps.Emit("log", map[string]any{
			"message": fmt.Sprintf("✓ 文档站点全部解析入库完成 (共 %d 篇文档已就绪)", len(docs)),
		})
	}
	reporter.Report(ctx, "文档站点导入完成", 100, true)
	log.Printf("[webdoc-ingest] web-doc job %s done: %s/%s docs=%d (go native firecrawl)", job.ID, job.Owner, job.Repo, len(docs))
	return IngestDone
}

func docFallbackTitle(path string) string {
	parts := strings.Split(path, "/")
	name := parts[len(parts)-1]
	if name == "" {
		return path
	}
	name = strings.TrimSuffix(name, ".md")
	name = strings.TrimSuffix(name, ".mdx")
	return name
}

func HydrateWebDocOutline(landingTopo *LandingTopology, docs []FirecrawlDoc, targetURL string) OutlineDraft {
	draft := OutlineDraft{
		Parts:    []OutlinePart{},
		Chapters: []StoredOutlineChapter{},
	}
	if len(docs) == 0 {
		return draft
	}

	docByPath := make(map[string]FirecrawlDoc, len(docs))
	docByHref := make(map[string]string)
	visitedDocs := make(map[string]bool, len(docs))
	visitedHashes := make(map[string]bool, len(docs))

	for _, d := range docs {
		docByPath[d.Path] = d
		docByHref[d.URL] = d.Path
		docByHref[d.Path] = d.Path

		if u, err := url.Parse(d.URL); err == nil && u.Path != "" {
			docByHref[u.Path] = d.Path
			if len(u.Path) > 1 {
				docByHref[strings.TrimSuffix(u.Path, "/")] = d.Path
			}
		}

		canon := CanonicalDocPathFromUrl(d.URL)
		if canon != "" {
			docByHref[canon] = d.Path
		}

		cleanPath := strings.TrimSuffix(strings.TrimPrefix(d.Path, "/"), ".md")
		cleanPath = strings.TrimSuffix(cleanPath, ".mdx")
		docByHref["/"+cleanPath] = d.Path
		docByHref[cleanPath] = d.Path
	}

	findDocPath := func(href string) (string, bool) {
		href = strings.TrimSpace(href)
		if href == "" {
			return "", false
		}
		if p, ok := docByHref[href]; ok {
			return p, true
		}
		trimmed := strings.TrimSuffix(href, "/")
		if p, ok := docByHref[trimmed]; ok {
			return p, true
		}
		if u, err := url.Parse(href); err == nil && u.Path != "" {
			cleanHref := u.Path
			if p, ok := docByHref[cleanHref]; ok {
				return p, true
			}
			if p, ok := docByHref[strings.TrimSuffix(cleanHref, "/")]; ok {
				return p, true
			}
		}
		canon := CanonicalDocPathFromUrl(href)
		if _, ok := docByPath[canon]; ok {
			return canon, true
		}
		if p, ok := docByHref[canon]; ok {
			return p, true
		}
		noSlash := strings.TrimPrefix(trimmed, "/")
		if _, ok := docByPath[noSlash+".md"]; ok {
			return noSlash + ".md", true
		}
		if _, ok := docByPath[noSlash+".mdx"]; ok {
			return noSlash + ".mdx", true
		}
		return "", false
	}

	chapterOrder := 0

	var sections []WebDocSection
	if landingTopo != nil && len(landingTopo.SidebarSections) > 0 {
		sections = landingTopo.SidebarSections
	}

	var appendItemNodes func(it WebDocNavItem, nodes *[]OutlineNode)
	appendItemNodes = func(it WebDocNavItem, nodes *[]OutlineNode) {
		if p, ok := findDocPath(it.Href); ok && !visitedDocs[p] {
			title := it.Title
			if title == "" {
				if d, exists := docByPath[p]; exists && d.Title != "" {
					title = d.Title
				} else {
					title = docFallbackTitle(p)
				}
			}
			*nodes = append(*nodes, OutlineNode{
				Title:      title,
				NodeType:   "doc",
				SourcePath: p,
			})
			visitedDocs[p] = true
			if d, exists := docByPath[p]; exists && d.ContentHash != "" {
				visitedHashes[d.ContentHash] = true
			}
		}
		for _, ch := range it.Children {
			appendItemNodes(ch, nodes)
		}
	}

	for _, sec := range sections {
		secChaptersAdded := 0
		for _, item := range sec.Items {
			var nodes []OutlineNode
			appendItemNodes(item, &nodes)

			if len(nodes) > 0 {
				chapterOrder++
				secChaptersAdded++
				chTitle := item.Title
				if chTitle == "" {
					chTitle = nodes[0].Title
				}
				if chTitle == "" {
					chTitle = docFallbackTitle(nodes[0].SourcePath)
				}
				draft.Chapters = append(draft.Chapters, StoredOutlineChapter{
					Title:         chTitle,
					ChapterType:   "doc",
					TeachingOrder: chapterOrder,
					Nodes:         nodes,
					PartTitle:     sec.Title,
				})
			}
		}
		if secChaptersAdded > 0 {
			draft.Parts = append(draft.Parts, OutlinePart{
				Title:         sec.Title,
				TeachingOrder: len(draft.Parts) + 1,
			})
		}
	}

	var orphanDocs []FirecrawlDoc
	for _, d := range docs {
		if !visitedDocs[d.Path] {
			if d.ContentHash != "" && visitedHashes[d.ContentHash] {
				continue
			}
			if d.ContentHash != "" {
				visitedHashes[d.ContentHash] = true
			}
			orphanDocs = append(orphanDocs, d)
		}
	}

	if len(orphanDocs) > 0 {
		if len(draft.Parts) > 0 {
			appendixPartTitle := "📎 附录与延伸文档"
			draft.Parts = append(draft.Parts, OutlinePart{
				Title:         appendixPartTitle,
				TeachingOrder: len(draft.Parts) + 1,
			})
			for _, od := range orphanDocs {
				chapterOrder++
				title := od.Title
				if title == "" {
					title = docFallbackTitle(od.Path)
				}
				draft.Chapters = append(draft.Chapters, StoredOutlineChapter{
					Title:         title,
					ChapterType:   "doc",
					TeachingOrder: chapterOrder,
					Nodes: []OutlineNode{{
						Title:      title,
						NodeType:   "doc",
						SourcePath: od.Path,
					}},
					PartTitle: appendixPartTitle,
				})
			}
		} else {
			for _, od := range orphanDocs {
				chapterOrder++
				title := od.Title
				if title == "" {
					title = docFallbackTitle(od.Path)
				}
				draft.Chapters = append(draft.Chapters, StoredOutlineChapter{
					Title:         title,
					ChapterType:   "doc",
					TeachingOrder: chapterOrder,
					Nodes: []OutlineNode{{
						Title:      title,
						NodeType:   "doc",
						SourcePath: od.Path,
					}},
				})
			}
		}
	}

	usedParts := make(map[string]bool)
	for _, ch := range draft.Chapters {
		if ch.PartTitle != "" {
			usedParts[ch.PartTitle] = true
		}
	}
	var filteredParts []OutlinePart
	for _, p := range draft.Parts {
		if usedParts[p.Title] {
			p.TeachingOrder = len(filteredParts) + 1
			filteredParts = append(filteredParts, p)
		}
	}
	draft.Parts = filteredParts

	return draft
}
