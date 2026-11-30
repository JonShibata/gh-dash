package data

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"
	gh "github.com/cli/go-gh/v2/pkg/api"
	graphql "github.com/cli/shurcooL-graphql"
	checks "github.com/dlvhdr/x/gh-checks"
	"github.com/shurcooL/githubv4"

	"github.com/dlvhdr/gh-dash/v4/internal/cachedaemon"
	"github.com/dlvhdr/gh-dash/v4/internal/config"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/theme"
)

type SuggestedReviewer struct {
	IsAuthor    bool
	IsCommenter bool
	Reviewer    struct {
		Login string
	}
}

type EnrichedPullRequestData struct {
	Url     string
	Number  int
	Title   string
	Body    string
	State   string
	IsDraft bool
	Author  struct {
		Login string
	}
	AuthorAssociation string
	UpdatedAt         time.Time
	CreatedAt         time.Time
	Mergeable         string
	ReviewDecision    string
	// MergeStateStatus from the single-PR query. GitHub computes it per PR
	// here, but loosely in bulk lists, so this one wins once it loads.
	MergeStateStatus MergeStateStatus `graphql:"mergeStateStatus"`
	Additions        int
	Deletions        int
	HeadRefName      string
	// HeadRefOid is the PR's newest commit. A review of another commit is of code
	// that has since been pushed over.
	HeadRefOid     string
	BaseRefName    string
	HeadRepository struct {
		Name string
	}
	HeadRef struct {
		Name string
	}
	Labels     PRLabels  `graphql:"labels(first: 6)"`
	Assignees  Assignees `graphql:"assignees(first: 3)"`
	Repository Repository
	// DefaultBranch carries the default branch's required status checks. A PR stacked on
	// another PR has a base that no ruleset covers, so GitHub reports its checks as not
	// required; this tells us which of them become required once the stack reaches the
	// default branch. Aliased so it does not clash with Repository above.
	DefaultBranch DefaultBranchRequirements  `graphql:"defaultBranch: repository"`
	Commits       LastCommitWithStatusChecks `graphql:"commits(last: 1)"`
	// Trimmed from last:100. Commits tab renders the list with status
	// stats; >30 commits in a single PR is rare and bumping this is a
	// per-tick rate-limit cost on auto-refresh.
	AllCommits AllCommits `graphql:"allCommits: commits(last: 30)"`
	// first:100 is GitHub's max page size. This is the on-demand per-PR
	// enrichment query, so fetching the full comment stream is cheap. A
	// chatty bot (e.g. an AI reviewer re-run several times) can easily push
	// a PR past a smaller window, silently dropping older comments from the
	// Activity tab. orderBy is UPDATED_AT because that is the only field
	// IssueCommentOrderField supports (CREATED_AT errors the whole query);
	// the Activity tab re-sorts by CreatedAt for display, so this only
	// affects which comments make the window when there are >100, not order.
	Comments      CommentsWithBody          `graphql:"comments(last: 100, orderBy: { field: UPDATED_AT, direction: DESC })"`
	ReviewThreads ReviewThreadsWithComments `graphql:"reviewThreads(last: 100)"`
	// Trimmed from last:100. ReviewRequests rarely exceeds 20 in
	// practice; the over-fetch was wasteful on every enrichment.
	ReviewRequests ReviewRequests `graphql:"reviewRequests(last: 20)"`
	// first:100 is GitHub's max page size. This is the on-demand per-PR
	// enrichment query, so fetching the full event stream here is cheap
	// (unlike the per-tick list query below, which trims aggressively).
	// A chatty AI reviewer alone can post a dozen+ review events on one PR,
	// so anything short of the max risks silently dropping some from the
	// Activity tab. Also feeds the unread-review notification count, which
	// wants the raw event stream — so this stays reviews(...), not the
	// deduped latest* connections below.
	Reviews Reviews `graphql:"reviews(last: 100)"`
	// The reviewers section uses these instead of Reviews. reviews(last: N)
	// returns individual review *events*, so a single chatty reviewer's many
	// events can fill the window and truncate distinct reviewers out of it.
	// latestReviews collapses to one node per author (catching every
	// reviewer, incl. comment-only ones); latestOpinionatedReviews gives the
	// latest APPROVED/CHANGES_REQUESTED per author so an approval isn't
	// masked by a later comment. Together they match GitHub's own reviewers
	// sidebar. first:100 is GitHub's max page size — one node per author, so
	// effectively unbounded in practice.
	LatestReviews            Reviews `graphql:"latestReviews(first: 100)"`
	LatestOpinionatedReviews Reviews `graphql:"latestOpinionatedReviews(first: 100)"`
	SuggestedReviewers       []SuggestedReviewer
	// first:100 is GitHub's max page size. This is the on-demand per-PR
	// enrichment query (not the per-tick list query below), so fetching the
	// full file list here is cheap. The Files tab reads from here once the PR
	// is enriched; PRs with >100 changed files would need a pagination loop.
	Files ChangedFiles `graphql:"files(first: 100)"`
}

type PullRequestData struct {
	Number int
	Title  string
	Body   string
	Author struct {
		Login string
	}
	AuthorAssociation string
	UpdatedAt         time.Time
	CreatedAt         time.Time
	Url               string
	State             string
	Mergeable         string
	ReviewDecision    string
	Additions         int
	Deletions         int
	HeadRefName       string
	HeadRefOid        string
	BaseRefName       string
	HeadRepository    struct {
		Name string
	}
	HeadRef struct {
		Name string
	}
	Repository Repository
	Assignees  Assignees `graphql:"assignees(first: 3)"`
	Comments   Comments  `graphql:"comments"`
	// first:100 is GitHub's max page size. The nodes only carry isResolved so the
	// list can flag PRs with unresolved threads; TotalCount stays the real total.
	ReviewThreads ReviewThreads `graphql:"reviewThreads(first: 100)"`
	Reviews       Reviews       `graphql:"reviews(last: 3)"`
	// Reviewer-sidebar fields. These used to live only on the per-PR
	// enrichment fetch, so the sidebar's Reviewers section showed
	// "Loading..." until that second round-trip returned (and the first PR
	// opened at startup had nothing to prefetch it). They are shallow
	// connections (one node per author, no nested comments), so carrying
	// them in the per-tick list query is cheap; the section now paints
	// immediately from Primary for every PR. The heavier enrichment still
	// upgrades them (larger page + suggestedReviewers). first:30 vs the
	// enrichment's 100 keeps the list-query cost down; >30 distinct
	// reviewers on one PR is effectively unheard of.
	ReviewRequests           ReviewRequests `graphql:"reviewRequests(last: 20)"`
	LatestReviews            Reviews        `graphql:"latestReviews(first: 30)"`
	LatestOpinionatedReviews Reviews        `graphql:"latestOpinionatedReviews(first: 30)"`
	Files                    ChangedFiles   `graphql:"files(first: 5)"`
	IsDraft                  bool
	IsInMergeQueue           bool
	// AutoMergeRequest is non-nil-shaped when `gh pr merge --auto` (or the
	// web UI equivalent) has been set — but the PR may still be waiting on
	// checks/approvals before the merge queue picks it up. Use the inner
	// EnabledBy.Login as a presence signal: empty string ⇒ not enabled.
	// (We don't use a pointer because shurcoolL-graphql doesn't round-trip
	// nullable struct fields cleanly without a custom UnmarshalJSON.)
	AutoMergeRequest struct {
		EnabledBy struct {
			Login string
		}
	} `graphql:"autoMergeRequest"`
	// MergeQueueEntry is non-empty (Position > 0) only when the PR has been
	// picked up by the merge queue. Use it for "QUEUED #N (1:15 to merge)"
	// style status display.
	MergeQueueEntry struct {
		Position             int
		State                string
		EstimatedTimeToMerge int
	} `graphql:"mergeQueueEntry"`
	Commits          Commits          `graphql:"commits(last: 1)"`
	Labels           PRLabels         `graphql:"labels(first: 6)"`
	MergeStateStatus MergeStateStatus `graphql:"mergeStateStatus"`
}

// HasAutoMerge reports whether auto-merge is enabled on this PR. Distinct
// from IsInMergeQueue: auto-merge is the request, queue is the actual
// pickup. A PR can be auto-merge-enabled without being queued yet
// (waiting on checks/approvals); once queued, both are typically true.
func (data PullRequestData) HasAutoMerge() bool {
	return data.AutoMergeRequest.EnabledBy.Login != ""
}

// FormatEstimatedTimeToMerge renders the queue ETA as H:MM (e.g. "1:15"
// for 1h 15m). Rounds to the nearest minute. Returns "" when no estimate.
func (data PullRequestData) FormatEstimatedTimeToMerge() string {
	secs := data.MergeQueueEntry.EstimatedTimeToMerge
	if secs <= 0 {
		return ""
	}
	totalMin := (secs + 30) / 60
	h, m := totalMin/60, totalMin%60
	return fmt.Sprintf("%d:%02d", h, m)
}

type CheckRun struct {
	Name       graphql.String
	Status     graphql.String
	Conclusion checks.CheckRunState
	DetailsUrl graphql.String
	// Summary is the markdown body that some CI integrations write to
	// surface job-level detail beyond a single pass/fail (e.g. Deepfield's
	// FI Tests posts a markdown table of per-job results). Lives directly
	// on CheckRun in the GraphQL schema — there is NO nested `output`
	// object, despite the parallel REST shape suggesting otherwise.
	Summary graphql.String
	// IsRequired is whether the repo's rules make this check block the merge.
	IsRequired graphql.Boolean `graphql:"isRequired(pullRequestNumber: $prNumber)"`
	CheckSuite struct {
		Creator struct {
			Login graphql.String
		}
		WorkflowRun struct {
			Workflow struct {
				Name graphql.String
			}
		}
	}
}

type StatusContext struct {
	Context   graphql.String
	State     graphql.String
	TargetUrl graphql.String
	// IsRequired is whether the repo's rules make this status block the merge.
	IsRequired graphql.Boolean `graphql:"isRequired(pullRequestNumber: $prNumber)"`
	Creator    struct {
		Login graphql.String
	}
}

type CheckSuiteNode struct {
	Status     graphql.String
	Conclusion graphql.String

	App struct {
		Name graphql.String
	}

	WorkflowRun struct {
		Workflow struct {
			Name graphql.String
		}
	}

	// CheckRuns.TotalCount distinguishes real workflows from
	// integration-subscription CheckSuites (e.g. Cursor, Figma) that sit
	// at status=QUEUED forever without ever producing a check-run. We
	// fetch with first:0 because we only care about the count.
	CheckRuns struct {
		TotalCount graphql.Int
	} `graphql:"checkRuns(first: 0)"`
}

type CheckSuites struct {
	TotalCount graphql.Int
	Nodes      []CheckSuiteNode
}

type StatusCheckRollupStats struct {
	State    checks.CommitState
	Contexts struct {
		TotalCount                 graphql.Int
		CheckRunCount              graphql.Int
		CheckRunCountsByState      []ContextCountByState
		StatusContextCount         graphql.Int
		StatusContextCountsByState []ContextCountByState
	} `graphql:"contexts(last: 1)"`
}

type AllCommits struct {
	Nodes []CommitNode
}

type CommitNode struct {
	Commit struct {
		Oid             string
		AbbreviatedOid  string
		CommittedDate   time.Time
		MessageHeadline string
		Author          struct {
			Name string
			User struct {
				Login string
			}
		}
		StatusCheckRollup StatusCheckRollupStats
	}
}

type LastCommitWithStatusChecks struct {
	Nodes []struct {
		Commit struct {
			Deployments struct {
				Nodes []struct {
					Task        graphql.String
					Description graphql.String
				}
			} `graphql:"deployments(last: 10)"`
			CommitUrl         graphql.String
			StatusCheckRollup struct {
				State    graphql.String
				Contexts struct {
					TotalCount                 graphql.Int
					CheckRunCount              graphql.Int
					CheckRunCountsByState      []ContextCountByState
					StatusContextCount         graphql.Int
					StatusContextCountsByState []ContextCountByState
					Nodes                      []struct {
						Typename      graphql.String `graphql:"__typename"`
						CheckRun      CheckRun       `graphql:"... on CheckRun"`
						StatusContext StatusContext  `graphql:"... on StatusContext"`
					}
				} `graphql:"contexts(last: 100)"`
			}
			// CheckSuites are fetched separately from StatusCheckRollup because
			// workflows awaiting approval (conclusion ACTION_REQUIRED) and workflows
			// still queued have no CheckRun objects yet, so they don’t appear in
			// StatusCheckRollup.contexts.
			CheckSuites CheckSuites `graphql:"checkSuites(last: 20)"`
		}
	}
	TotalCount int
}

type CommentsWithBody struct {
	TotalCount graphql.Int
	Nodes      []Comment
}

type ContextCountByState = struct {
	Count graphql.Int
	State checks.CheckRunState
}

type Commits struct {
	Nodes []struct {
		Commit struct {
			Deployments struct {
				Nodes []struct {
					Task        graphql.String
					Description graphql.String
				}
			} `graphql:"deployments(last: 10)"`
			CommitUrl         graphql.String
			StatusCheckRollup struct {
				State graphql.String
			}
		}
	}
	TotalCount int
}

type Comment struct {
	Author struct {
		Login string
	}
	// DatabaseId is the REST id behind the `#issuecomment-<id>` anchor.
	DatabaseId int
	Body       string
	UpdatedAt  time.Time
	CreatedAt  time.Time
}

type ReviewComment struct {
	Author struct {
		Login string
	}
	// DatabaseId is the REST-API integer id (a.k.a. PullRequestReviewComment.id
	// in the v3 API). The reply endpoint
	// `/repos/{o}/{r}/pulls/{n}/comments/{cid}/replies` requires this id —
	// the GraphQL node id won't work — so we surface it explicitly rather
	// than parsing it back out of `Url`.
	DatabaseId int
	// ReplyTo is non-nil-shaped only on replies; root thread comments leave
	// the inner DatabaseId at zero. We keep it as an inline struct (not a
	// pointer) because shurcoolL-graphql doesn't round-trip nullable
	// embedded structs cleanly — zero means "this is the root".
	ReplyTo struct {
		DatabaseId int
	}
	// DiffHunk is the patch fragment GitHub stores per inline comment so the
	// thread can render with code context even when the file changes later.
	// Fetched on every comment but rendered only above the thread root.
	DiffHunk  string
	Body      string
	UpdatedAt time.Time
	CreatedAt time.Time
	StartLine int
	Line      int
}

type ReviewComments struct {
	Nodes      []ReviewComment
	TotalCount int
}

type Comments struct {
	TotalCount int
}

// ReviewThreadState is the resolution state of one review thread, all the list
// view needs to flag unresolved ones.
type ReviewThreadState struct {
	IsResolved bool
}

type ReviewThreads struct {
	TotalCount int
	Nodes      []ReviewThreadState
}

type Review struct {
	Author struct {
		Login string
	}
	// AuthorActor is the author again, for the kind of account it is. Aliased so that
	// Author keeps its shape; "Bot" is an automation such as github-actions.
	AuthorActor struct {
		Typename string `graphql:"__typename"`
	} `graphql:"authorActor: author"`
	// Commit is the commit the review was left on.
	Commit struct {
		Oid string
	}
	// DatabaseId is the REST id behind the `#pullrequestreview-<id>` anchor.
	DatabaseId int
	Body       string
	State      string
	UpdatedAt  time.Time
	CreatedAt  time.Time
}

// IsBot reports whether the review was left by a bot account, such as github-actions,
// rather than a person.
func (r Review) IsBot() bool {
	return r.AuthorActor.Typename == "Bot"
}

// IsStaleFor reports whether the review was left on a commit other than head, so
// on code that has since been pushed over. Unknown commits are not stale.
func (r Review) IsStaleFor(head string) bool {
	return head != "" && r.Commit.Oid != "" && r.Commit.Oid != head
}

// ApprovalCounts splits the approvals among reviews, one per author as in
// latestOpinionatedReviews, into those from people and those from bots. A bot's
// approval of an earlier commit than head is counted apart, as staleBots: bots such
// as github-actions approve again on every push, so one of an old commit is not an
// approval of what is there now. A person's is kept, as GitHub keeps it.
func ApprovalCounts(reviews []Review, head string) (people, bots, staleBots int) {
	for _, r := range reviews {
		if r.State != "APPROVED" {
			continue
		}
		switch {
		case !r.IsBot():
			people++
		case r.IsStaleFor(head):
			staleBots++
		default:
			bots++
		}
	}
	return people, bots, staleBots
}

type Reviews struct {
	TotalCount int
	Nodes      []Review
}

type ReviewThread struct {
	Id           string
	IsOutdated   bool
	IsResolved   bool
	OriginalLine int
	StartLine    int
	Line         int
	Path         string
	// first:100 is GitHub's max page size: a thread a bot replies in on
	// every push (e.g. an AI reviewer) can easily exceed a smaller cap,
	// silently dropping its own older replies from the thread's detail.
	Comments ReviewComments `graphql:"comments(first: 100)"`
}

type ReviewThreadsWithComments struct {
	Nodes []ReviewThread
}

type ChangedFile struct {
	Additions  int
	Deletions  int
	Path       string
	ChangeType string
}

type ChangedFiles struct {
	TotalCount int
	Nodes      []ChangedFile
}

type RequestedReviewerUser struct {
	Login string `graphql:"login"`
}

type RequestedReviewerTeam struct {
	Slug string `graphql:"slug"`
	Name string `graphql:"name"`
}

type RequestedReviewerBot struct {
	Login string `graphql:"login"`
}

type RequestedReviewerMannequin struct {
	Login string `graphql:"login"`
}

type ReviewRequestNode struct {
	AsCodeOwner       bool `graphql:"asCodeOwner"`
	RequestedReviewer struct {
		User      RequestedReviewerUser      `graphql:"... on User"`
		Team      RequestedReviewerTeam      `graphql:"... on Team"`
		Bot       RequestedReviewerBot       `graphql:"... on Bot"`
		Mannequin RequestedReviewerMannequin `graphql:"... on Mannequin"`
	} `graphql:"requestedReviewer"`
}

type ReviewRequests struct {
	TotalCount int
	Nodes      []ReviewRequestNode
}

func (r ReviewRequestNode) GetReviewerDisplayName() string {
	if r.RequestedReviewer.User.Login != "" {
		return r.RequestedReviewer.User.Login
	}
	if r.RequestedReviewer.Team.Slug != "" {
		return r.RequestedReviewer.Team.Slug
	}
	if r.RequestedReviewer.Bot.Login != "" {
		return r.RequestedReviewer.Bot.Login
	}
	if r.RequestedReviewer.Mannequin.Login != "" {
		return r.RequestedReviewer.Mannequin.Login
	}
	return ""
}

func (r ReviewRequestNode) GetReviewerType() string {
	if r.RequestedReviewer.User.Login != "" {
		return "User"
	}
	if r.RequestedReviewer.Team.Slug != "" {
		return "Team"
	}
	if r.RequestedReviewer.Bot.Login != "" {
		return "Bot"
	}
	if r.RequestedReviewer.Mannequin.Login != "" {
		return "Mannequin"
	}
	return ""
}

// IsCopilot reports whether the requested reviewer is the Copilot review bot.
func (r ReviewRequestNode) IsCopilot() bool {
	return strings.HasPrefix(strings.ToLower(r.RequestedReviewer.Bot.Login), "copilot")
}

func (r ReviewRequestNode) IsTeam() bool {
	return r.RequestedReviewer.Team.Slug != ""
}

type PRLabel struct {
	Color string
	Name  string
}

type PRLabels struct {
	Nodes []Label
}

type MergeStateStatus string

type PageInfo struct {
	HasNextPage bool
	StartCursor string
	EndCursor   string
}

func (data PullRequestData) GetAuthor(theme theme.Theme, showAuthorIcon bool) string {
	author := data.Author.Login
	if showAuthorIcon {
		author += fmt.Sprintf(" %s", GetAuthorRoleIcon(data.AuthorAssociation, theme))
	}
	return author
}

func (data PullRequestData) GetTitle() string {
	return data.Title
}

func (data PullRequestData) GetRepoNameWithOwner() string {
	return data.Repository.NameWithOwner
}

func (data PullRequestData) GetRepoNameAndOwner() (owner, repoName string) {
	return data.Repository.Owner.Login, data.Repository.Name
}

func (data PullRequestData) GetNumber() int {
	return data.Number
}

func (data PullRequestData) GetUrl() string {
	return data.Url
}

func (data PullRequestData) GetUpdatedAt() time.Time {
	return data.UpdatedAt
}

func (data PullRequestData) GetCreatedAt() time.Time {
	return data.CreatedAt
}

// ToPullRequestData converts EnrichedPullRequestData to PullRequestData
// This is useful when we fetch a single PR and need basic PR fields
func (e EnrichedPullRequestData) ToPullRequestData() PullRequestData {
	return PullRequestData{
		Number:            e.Number,
		Title:             e.Title,
		Body:              e.Body,
		Author:            e.Author,
		AuthorAssociation: e.AuthorAssociation,
		UpdatedAt:         e.UpdatedAt,
		CreatedAt:         e.CreatedAt,
		Url:               e.Url,
		State:             e.State,
		Mergeable:         e.Mergeable,
		ReviewDecision:    e.ReviewDecision,
		MergeStateStatus:  e.MergeStateStatus,
		Additions:         e.Additions,
		Deletions:         e.Deletions,
		HeadRefName:       e.HeadRefName,
		BaseRefName:       e.BaseRefName,
		HeadRepository:    e.HeadRepository,
		HeadRef:           e.HeadRef,
		Repository:        e.Repository,
		Assignees:         e.Assignees,
		IsDraft:           e.IsDraft,
		Labels:            e.Labels,
		Files:             e.Files,
		// Note: Comments, ReviewThreads, Reviews, ReviewRequests, Commits
		// have different types in EnrichedPullRequestData vs PullRequestData
		// We leave them as zero values since the enriched data will be used instead
	}
}

func makePullRequestsQuery(query string) string {
	return fmt.Sprintf("is:pr archived:false %s sort:updated", query)
}

type PullRequestsResponse struct {
	Prs        []PullRequestData
	TotalCount int
	PageInfo   PageInfo
}

var (
	client       *gh.GraphQLClient
	cachedClient *gh.GraphQLClient
)

func SetClient(c *gh.GraphQLClient) {
	client = c
	cachedClient = c
}

// ClearEnrichmentCache clears the cached GraphQL client used for fetching
// enriched PR/Issue data. Call this when refreshing to ensure fresh data.
func ClearEnrichmentCache() {
	cachedClient = nil
	InvalidateSharedCache()
}

// IsEnrichmentCacheCleared returns true if the enrichment cache is cleared.
// This is primarily for testing purposes.
func IsEnrichmentCacheCleared() bool {
	return cachedClient == nil
}

func FetchPullRequests(query string, limit int, pageInfo *PageInfo) (PullRequestsResponse, error) {
	var err error
	if client == nil {
		if config.IsFeatureEnabled(config.FF_MOCK_DATA) {
			log.Info("using mock data", "server", "https://localhost:3000")
			http.DefaultTransport.(*http.Transport).TLSClientConfig = &tls.Config{
				InsecureSkipVerify: true,
			}
			client, err = gh.NewGraphQLClient(
				gh.ClientOptions{Host: "localhost:3000", AuthToken: "fake-token"},
			)
		} else {
			client, err = newGraphQLClient()
		}
	}

	if err != nil {
		return PullRequestsResponse{}, err
	}

	var queryResult struct {
		Search struct {
			Nodes []struct {
				PullRequest PullRequestData `graphql:"... on PullRequest"`
			}
			IssueCount int
			PageInfo   PageInfo
		} `graphql:"search(type: ISSUE, first: $limit, after: $endCursor, query: $query)"`
	}
	var endCursor *string
	if pageInfo != nil {
		endCursor = &pageInfo.EndCursor
	}
	variables := map[string]any{
		"query":     graphql.String(makePullRequestsQuery(query)),
		"limit":     graphql.Int(limit),
		"endCursor": (*graphql.String)(endCursor),
	}
	start := time.Now()
	log.Info("FetchPullRequests start", "query", query, "limit", limit)
	err = client.QueryWithContext(listLease(query, pageInfo == nil), "SearchPullRequests", &queryResult, variables)
	elapsed := time.Since(start)
	if err != nil {
		log.Error("FetchPullRequests failed", "query", query, "elapsed_ms", elapsed.Milliseconds(), "err", err)
		return PullRequestsResponse{}, err
	}
	log.Info("FetchPullRequests done", "query", query, "elapsed_ms", elapsed.Milliseconds(), "count", queryResult.Search.IssueCount)

	prs := make([]PullRequestData, 0, len(queryResult.Search.Nodes))
	for _, node := range queryResult.Search.Nodes {
		prs = append(prs, node.PullRequest)
	}

	return PullRequestsResponse{
		Prs:        prs,
		TotalCount: queryResult.Search.IssueCount,
		PageInfo:   queryResult.Search.PageInfo,
	}, nil
}

// FetchPullRequest fetches the PR open in the sidebar. Through the shared
// cache it leases the response, which keeps it fresh for as long as it is shown.
func FetchPullRequest(prUrl string) (EnrichedPullRequestData, error) {
	return fetchPullRequest(detailLease(prUrl), prUrl)
}

// FetchPullRequestForList fetches a PR's full check data for a row of the
// list, not for the sidebar. It takes no lease, so it never displaces the
// sidebar PR's, and a shared copy no older than maxAge will do.
func FetchPullRequestForList(prUrl string, maxAge time.Duration) (EnrichedPullRequestData, error) {
	return fetchPullRequest(cachedaemon.WithMaxAge(context.Background(), maxAge), prUrl)
}

func fetchPullRequest(ctx context.Context, prUrl string) (EnrichedPullRequestData, error) {
	var err error
	if client == nil {
		client, err = newGraphQLClient()
		if err != nil {
			return EnrichedPullRequestData{}, err
		}
	}

	var queryResult struct {
		Resource struct {
			PullRequest EnrichedPullRequestData `graphql:"... on PullRequest"`
		} `graphql:"resource(url: $url)"`
	}
	parsedUrl, err := url.Parse(prUrl)
	if err != nil {
		return EnrichedPullRequestData{}, err
	}
	prNumber, err := strconv.Atoi(path.Base(parsedUrl.Path))
	if err != nil {
		return EnrichedPullRequestData{}, fmt.Errorf("no PR number in %q: %w", prUrl, err)
	}
	variables := map[string]any{
		"url":      githubv4.URI{URL: parsedUrl},
		"prNumber": githubv4.Int(prNumber),
	}
	start := time.Now()
	log.Info("FetchPullRequest start", "url", prUrl)
	err = client.QueryWithContext(ctx, "FetchPullRequest", &queryResult, variables)
	elapsed := time.Since(start)
	if err != nil {
		log.Error("FetchPullRequest failed", "url", prUrl, "elapsed_ms", elapsed.Milliseconds(), "err", err)
		return EnrichedPullRequestData{}, err
	}
	log.Info("FetchPullRequest done", "url", prUrl, "elapsed_ms", elapsed.Milliseconds())

	return queryResult.Resource.PullRequest, nil
}
