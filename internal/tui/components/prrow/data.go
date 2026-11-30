package prrow

import (
	"time"

	ghchecks "github.com/dlvhdr/x/gh-checks"

	"github.com/dlvhdr/gh-dash/v4/internal/data"
)

type Data struct {
	Primary    *data.PullRequestData
	Enriched   data.EnrichedPullRequestData
	IsEnriched bool
	// ConflictParent is the number of the nearest PR below this one in its stack that
	// conflicts with its base; 0 when none does.
	ConflictParent int

	// ChecksVerdict is the overall CI state the Checks tab arrives at once it has
	// told required checks from non-required ones, for the commit ChecksVerdictCommit
	// (its URL). GitHub's rollup on the list turns FAILURE when any check fails,
	// required or not, so the list uses the verdict instead. Empty until computed.
	ChecksVerdict       ghchecks.CommitState
	ChecksVerdictCommit string
	ChecksVerdictAt     time.Time

	// Ready is what the PR's own data, not the bulk list, says about merging
	// it, for the commit ReadyCommit (its URL). The list's merge state is too
	// loose to trust: it is often UNKNOWN, and BLOCKED for PRs GitHub later
	// calls CLEAN. Unknown until the PR has been looked into.
	Ready       Readiness
	ReadyCommit string
	ReadyAt     time.Time
}

// Readiness is whether a PR can be merged, as the list's merge column shows it.
type Readiness int

const (
	// ReadinessUnknown covers every PR that is not known to be mergeable, and
	// is shown neutrally: blocked on reviews or checks, a draft, or not looked into yet.
	ReadinessUnknown Readiness = iota
	ReadinessReady
	ReadinessConflicts
	ReadinessBehind
)

// LastCommitUrl is the URL of the PR's newest commit as the list query knows it.
func (data Data) LastCommitUrl() string {
	if data.Primary == nil || len(data.Primary.Commits.Nodes) == 0 {
		return ""
	}
	return string(data.Primary.Commits.Nodes[0].Commit.CommitUrl)
}

// RollupState is the list's raw CI state: GitHub's rollup of the newest commit.
func (data Data) RollupState() ghchecks.CommitState {
	if data.Primary == nil || len(data.Primary.Commits.Nodes) == 0 {
		return ghchecks.CommitStateUnknown
	}
	return ghchecks.CommitState(data.Primary.Commits.Nodes[0].Commit.StatusCheckRollup.State)
}

// RollupFailing reports whether GitHub's rollup says a check failed.
func (data Data) RollupFailing() bool {
	s := data.RollupState()
	return s == ghchecks.CommitStateFailure || s == ghchecks.CommitStateError
}

// CIState is the CI state the list shows. It is the rollup, except that a
// failing rollup gives way to the Checks tab's verdict for the same commit:
// a failure of only non-required checks is a success there, and must be one
// in the list.
func (data Data) CIState() ghchecks.CommitState {
	if data.RollupFailing() && data.hasCurrentVerdict() {
		return data.ChecksVerdict
	}
	return data.RollupState()
}

func (data Data) hasCurrentVerdict() bool {
	return data.ChecksVerdict != "" && data.ChecksVerdictCommit != "" &&
		data.ChecksVerdictCommit == data.LastCommitUrl()
}

// VerdictPending reports whether the list cannot yet say if a failure is of a
// required check: GitHub's rollup fails, but the verdict for this commit has
// not come back. Showing the rollup then would flash a red cross that may turn
// green a moment later.
func (data Data) VerdictPending() bool {
	return data.RollupFailing() && !data.hasCurrentVerdict()
}

// UnresolvedThreads is the number of review threads not yet resolved. Once
// the PR is enriched it reads the per-PR data, which also follows a thread
// resolved from the sidebar before the next list refresh.
func (data Data) UnresolvedThreads() int {
	n := 0
	if data.IsEnriched {
		for _, t := range data.Enriched.ReviewThreads.Nodes {
			if !t.IsResolved {
				n++
			}
		}
		return n
	}
	if data.Primary == nil {
		return 0
	}
	for _, t := range data.Primary.ReviewThreads.Nodes {
		if !t.IsResolved {
			n++
		}
	}
	return n
}

// MergeState prefers the per-PR value over the list value, which GitHub computes loosely.
func (data Data) MergeState() data.MergeStateStatus {
	if data.IsEnriched && data.Enriched.MergeStateStatus != "" {
		return data.Enriched.MergeStateStatus
	}
	return data.Primary.MergeStateStatus
}

// HasConflict reports whether the PR itself conflicts with its base branch.
func (data Data) HasConflict() bool {
	if data.MergeState() == "DIRTY" {
		return true
	}
	if data.IsEnriched && data.Enriched.Mergeable != "" {
		return data.Enriched.Mergeable == "CONFLICTING"
	}
	return data.Primary.Mergeable == "CONFLICTING"
}

// MarkStackConflicts sets ConflictParent on every PR whose base chain, through other PRs in
// the list, reaches a PR that conflicts with its own base.
func MarkStackConflicts(prs []Data) {
	type key struct{ repo, branch string }
	byHead := make(map[key]int, len(prs))
	for i, p := range prs {
		byHead[key{p.Primary.Repository.NameWithOwner, p.Primary.HeadRefName}] = i
	}
	for i, p := range prs {
		prs[i].ConflictParent = 0
		seen := map[int]bool{i: true}
		curr := p
		for {
			parent, ok := byHead[key{curr.Primary.Repository.NameWithOwner, curr.Primary.BaseRefName}]
			if !ok || seen[parent] {
				break
			}
			seen[parent] = true
			curr = prs[parent]
			if curr.HasConflict() {
				prs[i].ConflictParent = curr.GetNumber()
				break
			}
		}
	}
}

func (data Data) GetTitle() string {
	return data.Primary.Title
}

func (data Data) GetRepoNameWithOwner() string {
	return data.Primary.Repository.NameWithOwner
}

func (data Data) GetNumber() int {
	return data.Primary.Number
}

func (data Data) GetUrl() string {
	return data.Primary.Url
}

func (data Data) GetUpdatedAt() time.Time {
	return data.Primary.UpdatedAt
}

func (data Data) GetCreatedAt() time.Time {
	return data.Primary.CreatedAt
}

// GetFirstFailedCheckUrl walks the last commit's check rollup and returns
// the details_url of the first failed CheckRun (or target_url for status
// contexts). Empty string if the PR isn't enriched, has no last commit,
// or has no failures. Matches the failure detection used by the checks
// stats so what the UI calls "failed" lines up with what we open.
func (data Data) GetFirstFailedCheckUrl() string {
	if !data.IsEnriched {
		return ""
	}
	commits := data.Enriched.Commits.Nodes
	if len(commits) == 0 {
		return ""
	}
	for _, n := range commits[0].Commit.StatusCheckRollup.Contexts.Nodes {
		switch string(n.Typename) {
		case "CheckRun":
			if ghchecks.IsConclusionAFailure(string(n.CheckRun.Conclusion)) &&
				n.CheckRun.DetailsUrl != "" {
				return string(n.CheckRun.DetailsUrl)
			}
		case "StatusContext":
			if ghchecks.IsConclusionAFailure(string(n.StatusContext.State)) &&
				n.StatusContext.TargetUrl != "" {
				return string(n.StatusContext.TargetUrl)
			}
		}
	}
	return ""
}

func (data Data) hasCurrentReadiness() bool {
	return data.ReadyCommit != "" && data.ReadyCommit == data.LastCommitUrl()
}

// isOpenPR reports whether the PR is open and not a draft.
func (data Data) isOpenPR() bool {
	return data.Primary != nil && data.Primary.State == "OPEN" && !data.Primary.IsDraft
}

// reviewBlocks reports whether the list's review decision rules out a merge.
func (data Data) reviewBlocks() bool {
	d := data.Primary.ReviewDecision
	return d == "CHANGES_REQUESTED" || d == "REVIEW_REQUIRED"
}

// MergeReadiness is what the merge column shows. A conflict is plain in the
// list's data. Ready needs the PR to have been looked into and nothing the
// list sees now to contradict it: a review decision, or checks that are no
// longer passing.
func (data Data) MergeReadiness() Readiness {
	if !data.isOpenPR() {
		return ReadinessUnknown
	}
	if data.HasConflict() || data.ConflictParent != 0 {
		return ReadinessConflicts
	}
	if !data.hasCurrentReadiness() {
		return ReadinessUnknown
	}
	switch data.Ready {
	case ReadinessReady:
		if data.reviewBlocks() || data.VerdictPending() {
			return ReadinessUnknown
		}
		switch data.CIState() {
		case ghchecks.CommitStateFailure, ghchecks.CommitStateError,
			ghchecks.CommitStatePending, ghchecks.CommitStateExpected:
			return ReadinessUnknown
		}
		return ReadinessReady
	case ReadinessBehind:
		return ReadinessBehind
	}
	return ReadinessUnknown
}

// ReadinessCandidate reports whether the list's data leaves open that the PR
// is ready to merge, so that it is worth looking into. A PR that is a draft,
// conflicts, needs a review or has checks that are not passing cannot be.
func (data Data) ReadinessCandidate() bool {
	if !data.isOpenPR() || data.HasConflict() || data.ConflictParent != 0 || data.reviewBlocks() {
		return false
	}
	switch data.RollupState() {
	case ghchecks.CommitStatePending, ghchecks.CommitStateExpected:
		return false
	}
	return true
}

// ReadinessStale reports whether the PR's readiness should be looked into again.
func (data Data) ReadinessStale(now time.Time, ttl time.Duration) bool {
	return !data.hasCurrentReadiness() || now.Sub(data.ReadyAt) >= ttl
}

// VerdictStale reports whether the checks verdict should be looked into again.
func (data Data) VerdictStale(now time.Time, ttl time.Duration) bool {
	return !data.hasCurrentVerdict() || now.Sub(data.ChecksVerdictAt) >= ttl
}

// opinionatedReviews is the latest approving or change-requesting review per
// author, from the PR's own data once it has it, else from the list.
func (d Data) opinionatedReviews() []data.Review {
	if d.IsEnriched {
		return d.Enriched.LatestOpinionatedReviews.Nodes
	}
	if d.Primary != nil {
		return d.Primary.LatestOpinionatedReviews.Nodes
	}
	return nil
}

// HeadOid is the PR's newest commit, from the PR's own data once it has it.
func (d Data) HeadOid() string {
	if d.IsEnriched && d.Enriched.HeadRefOid != "" {
		return d.Enriched.HeadRefOid
	}
	if d.Primary != nil {
		return d.Primary.HeadRefOid
	}
	return ""
}

// ApprovedByBotsOnly reports whether the PR is approved, but only by bots such as
// github-actions, on its newest commit. When who approved is not known, it is not.
func (d Data) ApprovedByBotsOnly() bool {
	people, bots, _ := data.ApprovalCounts(d.opinionatedReviews(), d.HeadOid())
	return people == 0 && bots > 0
}

// ApprovalIsStale reports whether the only approvals are bots' of an earlier commit:
// the PR was pushed to since, and the bot has not approved the new code. GitHub still
// counts such an approval, but it says nothing about what is there now.
func (d Data) ApprovalIsStale() bool {
	people, bots, stale := data.ApprovalCounts(d.opinionatedReviews(), d.HeadOid())
	return people == 0 && bots == 0 && stale > 0
}

// ChangesRequestedByBotsOnly reports whether the only reviews asking for changes
// are from bots. When who asked is not known, it is not.
func (d Data) ChangesRequestedByBotsOnly() bool {
	people, bots := 0, 0
	for _, r := range d.opinionatedReviews() {
		if r.State != "CHANGES_REQUESTED" {
			continue
		}
		if r.IsBot() {
			bots++
		} else {
			people++
		}
	}
	return people == 0 && bots > 0
}
