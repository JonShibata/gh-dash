package prview

import (
	"fmt"
	"math"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/dlvhdr/gh-dash/v4/internal/data"
	"github.com/dlvhdr/gh-dash/v4/internal/tui/components/prrow"
	ghchecks "github.com/dlvhdr/x/gh-checks"
)

type checkSectionStatus int

const (
	statusSuccess checkSectionStatus = iota
	statusFailure
	statusWaiting
	statusNonRequested
)

func (m *Model) renderChecksOverview() string {
	w := m.getIndentedContentWidth()

	if m.pr.Data.Primary.State == "MERGED" {
		return m.viewMergedStatus()
	}

	if m.pr.Data.Primary.State == "CLOSED" {
		return m.viewClosedStatus()
	}

	review, rStatus := m.viewReviewStatus()
	checks, cStatus := m.viewChecksStatus()
	merge, mStatus := m.viewMergeStatus()

	borderColor := m.ctx.Theme.FaintBorder
	if rStatus == statusFailure || cStatus == statusFailure || mStatus == statusFailure {
		borderColor = m.ctx.Theme.ErrorText
	} else if rStatus == statusSuccess && cStatus == statusSuccess && mStatus == statusSuccess {
		borderColor = m.ctx.Theme.SuccessText
	}

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Width(w)
	parts := make([]string, 0)
	if review != "" {
		parts = append(parts, review)
	}
	if checks != "" {
		parts = append(parts, checks)
	}
	if merge != "" {
		parts = append(parts, merge)
	}

	return box.Render(lipgloss.JoinVertical(lipgloss.Left, parts...))
}

// checksStatusOf is the status of the checks section for these counts: what
// viewChecksStatus shows, and what the PR list must agree with. The second result
// is false when there is nothing to report yet.
func checksStatusOf(stats checksStats) (checkSectionStatus, bool) {
	switch {
	case stats.failed > 0:
		return statusFailure, true
	case stats.awaitingApproval > 0, stats.inProgress > 0:
		return statusWaiting, true
	case stats.succeeded > 0 || stats.failedOptional > 0:
		return statusSuccess, true
	}
	return statusWaiting, false
}

// ChecksVerdict is the overall CI state of a PR as the Checks tab computes it:
// a failure of only non-required checks counts as success. It also returns the URL
// of the commit the verdict is for. ok is false until the PR is enriched with
// check data.
func ChecksVerdict(d *prrow.Data) (state ghchecks.CommitState, commitUrl string, ok bool) {
	if d == nil || !d.IsEnriched || len(d.Enriched.Commits.Nodes) == 0 {
		return "", "", false
	}
	m := Model{pr: &prrow.PullRequest{Data: d}}
	status, ok := checksStatusOf(m.getChecksStats())
	if !ok {
		return "", "", false
	}
	commitUrl = string(d.Enriched.Commits.Nodes[0].Commit.CommitUrl)
	switch status {
	case statusFailure:
		return ghchecks.CommitStateFailure, commitUrl, true
	case statusSuccess:
		return ghchecks.CommitStateSuccess, commitUrl, true
	}
	return ghchecks.CommitStatePending, commitUrl, true
}

// MergeReadiness is whether a PR can be merged as the Overview's merge box and
// header badge judge it, from the PR's own data. It also returns the URL of the
// commit it is for. ok is false until the PR is enriched.
func MergeReadiness(d *prrow.Data) (r prrow.Readiness, commitUrl string, ok bool) {
	if d == nil || d.Primary == nil || !d.IsEnriched || len(d.Enriched.Commits.Nodes) == 0 {
		return prrow.ReadinessUnknown, "", false
	}
	m := Model{pr: &prrow.PullRequest{Data: d}}
	in := m.mergeInputs()
	commitUrl = string(d.Enriched.Commits.Nodes[0].Commit.CommitUrl)
	_, kind := mergeBadge(in)
	switch {
	case kind == mergeReady:
		return prrow.ReadinessReady, commitUrl, true
	case in.conflict || in.conflictParent != 0:
		return prrow.ReadinessConflicts, commitUrl, true
	case in.state == "BEHIND":
		return prrow.ReadinessBehind, commitUrl, true
	}
	return prrow.ReadinessUnknown, commitUrl, true
}

func (m *Model) viewChecksStatus() (string, checkSectionStatus) {
	checks := ""

	if !m.pr.Data.IsEnriched {
		return m.viewCheckCategory(
			m.ctx.Styles.Common.WaitingGlyph,
			"Loading...",
			"",
			false,
		), statusWaiting
	}

	stats := m.getChecksStats()
	var icon, title string
	var status checkSectionStatus

	statStrs := make([]string, 0)
	if stats.failed > 0 {
		icon = m.ctx.Styles.Common.FailureGlyph
		title = "Some checks were not successful"
		status = statusFailure
	} else if stats.awaitingApproval > 0 {
		icon = m.ctx.Styles.Common.ActionRequiredGlyph
		title = "Workflows awaiting approval"
		status = statusWaiting
	} else if stats.inProgress > 0 {
		icon = m.ctx.Styles.Common.WaitingGlyph
		title = "Some checks haven’t completed yet"
		status = statusWaiting
	} else if stats.succeeded > 0 || stats.failedOptional > 0 {
		icon = m.ctx.Styles.Common.CheckGlyph
		title = "All checks have passed"
		if stats.failedOptional > 0 {
			title = "All required checks have passed"
		}
		status = statusSuccess
	} else {
		return "", statusWaiting
	}

	if stats.failed > 0 {
		statStrs = append(statStrs, fmt.Sprintf("%d failing", stats.failed))
	}
	if stats.failedOptional > 0 {
		statStrs = append(statStrs, fmt.Sprintf("%d non-required failing", stats.failedOptional))
	}
	if stats.awaitingApproval > 0 {
		statStrs = append(statStrs, fmt.Sprintf("%d awaiting approval", stats.awaitingApproval))
	}
	if stats.inProgress > 0 {
		statStrs = append(statStrs, fmt.Sprintf("%d in progress", stats.inProgress))
	}
	if stats.skipped > 0 {
		statStrs = append(statStrs, fmt.Sprintf("%d skipped", stats.skipped))
	}
	if stats.neutral > 0 {
		statStrs = append(statStrs, fmt.Sprintf("%d neutral", stats.neutral))
	}
	if stats.succeeded > 0 {
		statStrs = append(statStrs, fmt.Sprintf("%d successful", stats.succeeded))
	}
	if title != "" {
		checksBar := m.viewChecksBar()
		checksBottom := lipgloss.JoinVertical(
			lipgloss.Left,
			strings.Join(statStrs, ", "),
			checksBar,
		)
		checks = m.viewCheckCategory(icon, title, checksBottom, false)
	}
	return checks, status
}

// mergeInputs are the facts the merge headline is chosen from.
type mergeInputs struct {
	state          data.MergeStateStatus
	conflict       bool
	conflictParent int
	isDraft        bool
	reviewDecision string
	enriched       bool
	checks         checksStats
}

type mergeKind int

const (
	mergeReady mergeKind = iota
	mergeBlocked
	mergeDraft
	mergeWaiting
)

// mergeHeadline picks the merge box title and the reason it is not ready, like GitHub's box.
func mergeHeadline(in mergeInputs) (string, string, mergeKind) {
	switch {
	case in.conflict:
		return "This branch has conflicts that must be resolved", "", mergeBlocked
	case in.conflictParent != 0:
		return "A pull request below this one in the stack has conflicts",
			fmt.Sprintf("Resolve the conflicts in #%d first", in.conflictParent), mergeBlocked
	case in.state == "CLEAN" || in.state == "UNSTABLE" || in.state == "HAS_HOOKS":
		return "Ready to merge", "All requirements are met", mergeReady
	case in.isDraft:
		return "This pull request is still a work in progress",
			"Draft pull requests cannot be merged", mergeDraft
	case in.state == "BEHIND":
		return "This branch is out of date with the base branch", "", mergeBlocked
	case in.state == "BLOCKED":
		return "Merging is blocked", blockedReason(in), mergeBlocked
	}
	return "Checking merge status", "", mergeWaiting
}

func blockedReason(in mergeInputs) string {
	switch {
	case in.enriched && in.checks.failed > 0:
		return fmt.Sprintf("%d checks failing", in.checks.failed)
	case in.enriched && in.checks.inProgress+in.checks.awaitingApproval > 0:
		return fmt.Sprintf("%d checks pending", in.checks.inProgress+in.checks.awaitingApproval)
	case in.reviewDecision == "CHANGES_REQUESTED":
		return "Changes requested"
	case in.reviewDecision != "APPROVED":
		return "Needs approval"
	}
	return "Blocked by repository rules"
}

func (m *Model) mergeInputs() mergeInputs {
	d := m.pr.Data
	in := mergeInputs{
		state:          d.MergeState(),
		conflict:       d.HasConflict(),
		conflictParent: d.ConflictParent,
		isDraft:        d.Primary.IsDraft,
		reviewDecision: d.Primary.ReviewDecision,
		enriched:       d.IsEnriched,
	}
	if d.IsEnriched {
		in.checks = m.getChecksStats()
	}
	return in
}

// mergeBadge is the one-line form of the merge box for the header: a short
// label and its kind. The label is the box's own wording, shortened.
func mergeBadge(in mergeInputs) (string, mergeKind) {
	// Until the PR's own data is in, merge state and checks come from the bulk
	// list, which GitHub fills in loosely: it can say ready for a PR that is
	// not, or blocked for one that is. A draft is a plain fact either way.
	if !in.enriched && !in.isDraft {
		return "Checking merge status", mergeWaiting
	}
	title, subtitle, kind := mergeHeadline(in)
	switch {
	case in.conflict:
		return "Conflicts", kind
	case in.conflictParent != 0:
		return fmt.Sprintf("Conflicts in #%d", in.conflictParent), kind
	case kind == mergeReady:
		return title, kind
	case kind == mergeDraft:
		return "Draft", kind
	case in.state == "BEHIND":
		return "Out of date", kind
	case kind == mergeBlocked:
		return subtitle, kind
	}
	return "Checking merge status", kind
}

// readyGlyph is the icon for a PR that is ready to merge: the check in a circle, or a
// green robot when the only approvals are bots', so the status does not suggest a person
// signed off.
func (m *Model) readyGlyph() string {
	if m.pr.Data.ApprovedByBotsOnly() {
		return m.ctx.Styles.Common.BotGlyph
	}
	return m.ctx.Styles.Common.SuccessGlyph
}

func (m *Model) viewMergeStatus() (string, checkSectionStatus) {
	title, subtitle, kind := mergeHeadline(m.mergeInputs())

	var icon string
	var status checkSectionStatus
	switch kind {
	case mergeReady:
		icon, status = m.readyGlyph(), statusSuccess
	case mergeBlocked:
		icon, status = m.ctx.Styles.Common.FailureGlyph, statusFailure
	case mergeDraft:
		icon, status = m.ctx.Styles.Common.DraftGlyph, statusWaiting
	default:
		icon, status = m.ctx.Styles.Common.WaitingGlyph, statusWaiting
	}
	return m.viewCheckCategory(icon, title, subtitle, true), status
}

func (m *Model) viewMergedStatus() string {
	w := m.getIndentedContentWidth()
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(m.ctx.Styles.Colors.MergedPR).
		Width(w)
	return box.Render(m.viewCheckCategory(
		m.ctx.Styles.Common.MergedGlyph,
		"Pull request successfully merged and closed",
		"The branch has been merged",
		true,
	))
}

func (m *Model) viewClosedStatus() string {
	w := m.getIndentedContentWidth()
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(m.ctx.Theme.FaintBorder).
		Width(w)
	return box.Render(m.viewCheckCategory(
		"",
		"Closed with unmerged commits",
		"This pull request is closed",
		true,
	))
}

func (m *Model) viewReviewStatus() (string, checkSectionStatus) {
	pr := m.pr
	if pr.Data == nil {
		return "", statusWaiting
	}

	var icon, title, subtitle string
	var status checkSectionStatus
	numReviewOwners := m.numRequestedReviewOwners()

	numApproving, numChangesRequested, numPending, numCommented := 0, 0, 0, 0

	for _, node := range pr.Data.Primary.Reviews.Nodes {
		switch node.State {
		case "APPROVED":
			numApproving++
		case "CHANGES_REQUESTED":
			numChangesRequested++
		case "PENDING":
			numPending++
		case "COMMENTED":
			numCommented++
		}
	}

	switch pr.Data.Primary.ReviewDecision {
	case "APPROVED":
		icon = m.ctx.Styles.Common.CheckGlyph
		title = "Changes approved"
		subtitle = fmt.Sprintf("%d approving reviews", numApproving)
		status = statusSuccess
		_, _, opinionated, _ := m.reviewerSources()
		people, bots, stale := data.ApprovalCounts(opinionated, pr.Data.HeadOid())
		switch {
		case people+bots > 0:
			subtitle = approvalSubtitle(people, bots)
			if people == 0 {
				icon = m.ctx.Styles.Common.BotGlyph
			}
		case stale > 0:
			// Only a bot's approval of code since pushed over: GitHub still counts it,
			// but it is not an approval of what is there now.
			icon = m.ctx.Styles.Common.WaitingGlyph
			subtitle = "The bot's approval is of an earlier commit"
			status = statusWaiting
		}
	case "CHANGES_REQUESTED":
		icon = m.ctx.Styles.Common.FailureGlyph
		title = "Changes requested"
		subtitle = fmt.Sprintf("%d requested changes", numChangesRequested)
		status = statusFailure
	case "REVIEW_REQUIRED":
		icon = pr.Ctx.Styles.Common.WaitingGlyph
		title = "Review Required"

		branchRules := m.pr.Data.Primary.Repository.BranchProtectionRules.Nodes
		if len(branchRules) > 0 && branchRules[0].RequiresCodeOwnerReviews && numApproving < 1 {
			subtitle = "Code owner review required"
			status = statusFailure
		} else if numApproving < numReviewOwners {
			subtitle = "Code owner review required"
			status = statusFailure
		} else if len(branchRules) > 0 && numApproving <
			branchRules[0].RequiredApprovingReviewCount {
			subtitle = fmt.Sprintf("Need %d more approval",
				branchRules[0].RequiredApprovingReviewCount-numApproving)
			status = statusWaiting
		} else if numCommented > 0 {
			subtitle = fmt.Sprintf("%d reviewers left comments", numCommented)
			status = statusWaiting
		}
	default:
		icon = pr.Ctx.Styles.Common.PersonGlyph
		title = "Reviews"
		subtitle = "None requested"
		status = statusNonRequested
	}

	return m.viewCheckCategory(icon, title, subtitle, false), status
}

// approvalSubtitle counts the approvals, saying how many are a bot's, such as github-actions',
// so an approval by automation is not taken for a person's.
func approvalSubtitle(people, bots int) string {
	total := people + bots
	noun := "approving reviews"
	if total == 1 {
		noun = "approving review"
	}
	switch {
	case bots == 0:
		return fmt.Sprintf("%d %s", total, noun)
	case people == 0:
		return fmt.Sprintf("%d %s (bot)", total, noun)
	}
	return fmt.Sprintf("%d %s (%d bot)", total, noun, bots)
}

func (m *Model) viewCheckCategory(icon, title, subtitle string, isLast bool) string {
	w := m.getIndentedContentWidth() - 2
	part := lipgloss.NewStyle().
		Border(lipgloss.NormalBorder(), false, false, !isLast, false).
		BorderForeground(m.ctx.Theme.FaintBorder).
		Width(w).
		Padding(1)

	sTitle := lipgloss.NewStyle().Bold(true)
	sSub := lipgloss.NewStyle().Foreground(m.ctx.Theme.FaintText)

	category := lipgloss.JoinHorizontal(lipgloss.Top, icon, " ", sTitle.Render(title))

	if subtitle != "" {
		category = lipgloss.JoinVertical(
			lipgloss.Left,
			category,
			sSub.MarginLeft(2).Render(subtitle),
		)
	}
	if category == "" {
		return ""
	}
	return part.Render(category)
}

func (m *Model) viewChecksBar() string {
	w := m.getIndentedContentWidth() - 6
	stats := m.getChecksStats()
	total := float64(
		stats.failed + stats.failedOptional + stats.skipped + stats.neutral + stats.succeeded + stats.inProgress + stats.awaitingApproval,
	)
	numSections := 0
	if stats.failed > 0 {
		numSections++
	}
	if stats.failedOptional > 0 {
		numSections++
	}
	if stats.awaitingApproval > 0 {
		numSections++
	}
	if stats.inProgress > 0 {
		numSections++
	}
	if stats.skipped > 0 || stats.neutral > 0 {
		numSections++
	}
	if stats.succeeded > 0 {
		numSections++
	}
	// subtract number of spacers
	w -= numSections - 1
	if w < 0 {
		w = 0
	}

	sections := make([]string, 0)
	if stats.failed > 0 {
		failWidth := int(math.Floor((float64(stats.failed) / total) * float64(w)))
		sections = append(sections, lipgloss.NewStyle().Width(failWidth).Foreground(
			m.ctx.Theme.ErrorText).Height(1).Render(strings.Repeat("▃", failWidth)))
	}
	if stats.failedOptional > 0 {
		optWidth := int(math.Floor((float64(stats.failedOptional) / total) * float64(w)))
		sections = append(sections, lipgloss.NewStyle().Width(optWidth).Foreground(
			optionalFailColor).Height(1).Render(strings.Repeat("▃", optWidth)))
	}
	if stats.awaitingApproval > 0 {
		awWidth := int(math.Floor((float64(stats.awaitingApproval) / total) * float64(w)))
		sections = append(sections, lipgloss.NewStyle().Width(awWidth).Foreground(
			m.ctx.Theme.WarningText).Height(1).Render(strings.Repeat("▃", awWidth)))
	}
	if stats.inProgress > 0 {
		ipWidth := int(math.Floor((float64(stats.inProgress) / total) * float64(w)))
		sections = append(sections, lipgloss.NewStyle().Width(ipWidth).Foreground(
			m.ctx.Theme.WarningText).Height(1).Render(strings.Repeat("▃", ipWidth)))
	}
	if stats.skipped > 0 || stats.neutral > 0 {
		skipWidth := int(math.Floor((float64(stats.skipped+stats.neutral) / total) * float64(w)))
		sections = append(sections, lipgloss.NewStyle().Width(skipWidth).Foreground(
			m.ctx.Theme.FaintText).Height(1).Render(strings.Repeat("▃", skipWidth)))
	}
	if stats.succeeded > 0 {
		succWidth := int(math.Floor((float64(stats.succeeded) / total) * float64(w)))
		sections = append(sections, lipgloss.NewStyle().Width(succWidth).Foreground(
			m.ctx.Theme.SuccessText).Height(1).Render(strings.Repeat("▃", succWidth)))
	}

	return strings.Join(sections, " ")
}

func renderCheckRunName(checkRun data.CheckRun) string {
	var parts []string
	creator := strings.TrimSpace(string(checkRun.CheckSuite.Creator.Login))
	if creator != "" {
		parts = append(parts, creator)
	}

	workflow := strings.TrimSpace(string(checkRun.CheckSuite.WorkflowRun.Workflow.Name))
	if workflow != "" {
		parts = append(parts, workflow)
	}

	name := strings.TrimSpace(string(checkRun.Name))
	if name != "" {
		parts = append(parts, name)
	}

	return lipgloss.JoinHorizontal(
		lipgloss.Top,
		strings.Join(parts, "/"),
	)
}

type CheckCategory int

const (
	CheckWaiting CheckCategory = iota
	CheckFailure
	CheckSuccess
)

// renderCheckBadge returns a solid-background pill for a check status, e.g.
// " ✓ PASS ", " ✗ FAIL ", " ● PEND ". Heavier visual weight than a plain
// glyph so failures and pending counts pop in a busy checks list.
func (m *Model) renderCheckBadge(category CheckCategory) string {
	style := lipgloss.NewStyle().
		Bold(true).
		Foreground(m.ctx.Theme.InvertedText).
		Padding(0, 1)
	switch category {
	case CheckFailure:
		return style.Background(m.ctx.Theme.ErrorText).Render("✗ FAIL")
	case CheckWaiting:
		return style.Background(m.ctx.Theme.WarningText).Render("● PEND")
	case CheckSuccess:
		return style.Background(m.ctx.Theme.SuccessText).Render("✓ PASS")
	default:
		return style.Background(m.ctx.Theme.FaintText).Render("· SKIP")
	}
}

// optionalFailColor marks a failing check that does not block the merge. Purple keeps it
// apart from blocking failures (red) and running checks (yellow).
var optionalFailColor = lipgloss.Color("#A371F7")

// renderOptionalFailBadge is the pill for a failing check that does not block the merge, in
// a different colour from a blocking failure.
func (m *Model) renderOptionalFailBadge() string {
	return lipgloss.NewStyle().
		Bold(true).
		Foreground(m.ctx.Theme.InvertedText).
		Background(optionalFailColor).
		Padding(0, 1).
		Render("✗ FAIL")
}

func (m *Model) optionalFailTail() string {
	return "  " + lipgloss.NewStyle().Foreground(optionalFailColor).Render("(not required)")
}

// categoryFromState maps an authoritative GitHub check state — a StatusContext
// state, or a CheckRun's status-when-waiting-else-conclusion — to a
// CheckCategory. Single source of truth for renderCheckRunConclusion,
// renderStatusContextConclusion, and authoritativeCheckCategories.
func categoryFromState(state string) CheckCategory {
	switch {
	case ghchecks.IsStatusWaiting(state):
		return CheckWaiting
	case ghchecks.IsConclusionAFailure(state):
		return CheckFailure
	default:
		return CheckSuccess
	}
}

// authoritativeCheckCategories returns each check context's category as GitHub
// itself reports it (StatusContext state, or CheckRun status/conclusion),
// keyed by check name, for the PR's last commit.
//
// It reconciles FI Tests sub-jobs: gha_fi_test_manager posts a StatusContext
// per sub-job carrying the real pending/success/failure state, but the "FI
// Tests" markdown summary we expand only reflects each sub-job's latest
// *attempt*. A sub-job being retried reads "❌ failure" in the table while its
// context is still PENDING (and the parent "FI Tests" check is IN_PROGRESS) —
// which is exactly what GitHub shows. Preferring the context state keeps our
// expanded rows aligned with GitHub's rollup.
func (m *Model) authoritativeCheckCategories() map[string]CheckCategory {
	cats := make(map[string]CheckCategory)
	commits := m.pr.Data.Enriched.Commits.Nodes
	if len(commits) == 0 {
		return cats
	}
	for _, node := range commits[0].Commit.StatusCheckRollup.Contexts.Nodes {
		switch node.Typename {
		case "CheckRun":
			cr := node.CheckRun
			state := string(cr.Conclusion)
			if ghchecks.IsStatusWaiting(string(cr.Status)) {
				state = string(cr.Status)
			}
			cats[string(cr.Name)] = categoryFromState(state)
		case "StatusContext":
			cats[string(node.StatusContext.Context)] = categoryFromState(
				string(node.StatusContext.State),
			)
		}
	}
	return cats
}

func (m *Model) renderCheckRunConclusion(checkRun data.CheckRun) (CheckCategory, string) {
	state := string(checkRun.Conclusion)
	if ghchecks.IsStatusWaiting(string(checkRun.Status)) {
		state = string(checkRun.Status)
	}
	category := categoryFromState(state)
	return category, m.renderCheckBadge(category)
}

func (m *Model) renderStatusContextConclusion(
	statusContext data.StatusContext,
) (CheckCategory, string) {
	category := categoryFromState(string(statusContext.State))
	return category, m.renderCheckBadge(category)
}

func renderStatusContextName(statusContext data.StatusContext) string {
	var parts []string
	creator := strings.TrimSpace(string(statusContext.Creator.Login))
	if creator != "" {
		parts = append(parts, creator)
	}

	context := strings.TrimSpace(string(statusContext.Context))
	if context != "" && context != "/" {
		parts = append(parts, context)
	}
	return lipgloss.JoinHorizontal(
		lipgloss.Top,
		strings.Join(parts, "/"),
	)
}

func (sidebar *Model) renderChecks() string {
	title := sidebar.ctx.Styles.Common.MainTextStyle.MarginBottom(1).
		Underline(true).
		Render(" All Checks")

	commits := sidebar.pr.Data.Enriched.Commits.Nodes
	if len(commits) == 0 {
		return lipgloss.JoinVertical(
			lipgloss.Left,
			title,
			"Loading...",
		)
	}

	failures := make([]string, 0)
	waiting := make([]string, 0)
	rest := make([]string, 0)
	awaitingApproval := make([]string, 0)
	pending := make([]string, 0)

	lastCommit := commits[0]

	// Per-check authoritative states from GitHub's rollup, used to reconcile
	// expanded FI Tests sub-jobs against what GitHub actually reports.
	authStates := sidebar.authoritativeCheckCategories()
	optional := sidebar.optionalCheckNames()
	optionalFailures := make([]string, 0)

	// Collect check suites that don't appear in statusCheckRollup
	for _, suite := range lastCommit.Commit.CheckSuites.Nodes {
		workflowName := strings.TrimSpace(string(suite.WorkflowRun.Workflow.Name))
		if workflowName == "" {
			workflowName = strings.TrimSpace(string(suite.App.Name))
		}
		if workflowName == "" {
			workflowName = "Workflow"
		}

		if suite.Conclusion == "ACTION_REQUIRED" {
			// Workflow requires approval before it can run
			check := lipgloss.JoinHorizontal(
				lipgloss.Top,
				sidebar.ctx.Styles.Common.ActionRequiredGlyph,
				" ",
				workflowName,
			)
			awaitingApproval = append(awaitingApproval, check)
		} else if suite.Conclusion == "" && suite.CheckRuns.TotalCount > 0 &&
			(suite.Status == "QUEUED" || suite.Status == "PENDING" || suite.Status == "WAITING") {
			// Workflow is genuinely queued/pending (no conclusion yet,
			// has produced check-runs in the past or is about to). Skip
			// when conclusion is set (already finished) OR when no
			// check-runs exist (integration subscription noise like
			// Cursor / Figma that never actually run anything).
			check := lipgloss.JoinHorizontal(
				lipgloss.Top,
				sidebar.ctx.Styles.Common.WaitingGlyph,
				" ",
				workflowName,
			)
			pending = append(pending, check)
		}
	}

	// Build a set of reported check names to compare against required checks
	reportedChecks := make(map[string]bool)
	// Dedup by check name within this render pass. CheckRun and StatusContext
	// can mirror each other for the same check (Jenkins does this routinely),
	// which would otherwise render the same row twice. Mirrors the `seen` map
	// in getChecksStats.
	seen := make(map[string]bool)

	// Pre-pass: collect FI sub-job names from any "FI Tests" check-run.
	// gha_fi_test_manager publishes both an aggregate "FI Tests" check
	// AND a per-sub-job CheckRun (Auth_FI_Tests, BGP_FI_Tests, etc.)
	// posted via dfJenkinsGithubUser. Without this dedup, sub-jobs render
	// twice — once expanded under FI Tests, once as standalone rows.
	// gplm uses the same fi_job_names skip set for the same reason.
	fiSubJobNames := make(map[string]bool)
	for _, node := range lastCommit.Commit.StatusCheckRollup.Contexts.Nodes {
		if node.Typename != "CheckRun" {
			continue
		}
		if subJobs, _ := parseFITests(node.CheckRun, authStates); len(subJobs) > 0 {
			for _, j := range subJobs {
				fiSubJobNames[j.Name] = true
			}
		}
	}

	for _, node := range lastCommit.Commit.StatusCheckRollup.Contexts.Nodes {
		var category CheckCategory
		var check string
		var checkName string
		var checkUrl string
		switch node.Typename {
		case "CheckRun":
			checkRun := node.CheckRun
			// FI Tests posts a markdown table of per-job results in its
			// summary. Expand it into one row per sub-job (matching the
			// per-check rendering style) so the user sees individual
			// failures without leaving gh-dash. Falls through to normal
			// rendering when the summary is empty / the parser yields
			// nothing.
			if subJobs, _ := parseFITests(checkRun, authStates); len(subJobs) > 0 {
				for _, j := range subJobs {
					isOptionalFail := j.Category == CheckFailure && optional[j.Name]
					row := sidebar.renderFISubJobRow(j, isOptionalFail)
					reportedChecks[j.Name] = true
					switch j.Category {
					case CheckWaiting:
						waiting = append(waiting, row)
					case CheckFailure:
						target := &failures
						if isOptionalFail {
							target = &optionalFailures
						}
						*target = append(*target, row)
						if j.URL != "" {
							urlLine := lipgloss.NewStyle().
								Foreground(sidebar.ctx.Theme.FaintText).
								PaddingLeft(8).
								Render("→ " + j.URL)
							*target = append(*target, urlLine)
						}
					default:
						rest = append(rest, row)
					}
				}
				continue
			}
			// Skip per-sub-job CheckRuns whose name we already rendered as
			// part of the expanded FI Tests block (see fiSubJobNames pre-
			// pass above).
			if fiSubJobNames[string(checkRun.Name)] {
				continue
			}
			var renderedStatus string
			category, renderedStatus = sidebar.renderCheckRunConclusion(checkRun)
			checkName = string(checkRun.Name)
			checkUrl = string(checkRun.DetailsUrl)
			name := renderCheckRunName(checkRun)
			if category == CheckFailure && optional[checkName] {
				renderedStatus = sidebar.renderOptionalFailBadge()
				name += sidebar.optionalFailTail()
			} else if category == CheckFailure {
				name += sidebar.deferredRequiredTail(checkName)
			}
			check = lipgloss.JoinHorizontal(lipgloss.Top, renderedStatus, " ", name)
		case "StatusContext":
			statusContext := node.StatusContext
			// Skip the StatusContext duplicates of FI sub-jobs too.
			// `gh pr checks` blends statuses with check-runs; without
			// this filter every Auth_FI_Tests / BGP_FI_Tests etc. would
			// also show up under its StatusContext form.
			if fiSubJobNames[string(statusContext.Context)] {
				continue
			}
			var status string
			category, status = sidebar.renderStatusContextConclusion(statusContext)
			checkName = string(statusContext.Context)
			checkUrl = string(statusContext.TargetUrl)
			name := renderStatusContextName(statusContext)
			if category == CheckFailure && optional[checkName] {
				status = sidebar.renderOptionalFailBadge()
				name += sidebar.optionalFailTail()
			} else if category == CheckFailure {
				name += sidebar.deferredRequiredTail(checkName)
			}
			check = lipgloss.JoinHorizontal(lipgloss.Top, status, " ", name)
		}

		if checkName != "" {
			if seen[checkName] {
				continue
			}
			seen[checkName] = true
		}
		reportedChecks[checkName] = true

		switch category {
		case CheckWaiting:
			waiting = append(waiting, check)
		case CheckFailure:
			target := &failures
			if optional[checkName] {
				target = &optionalFailures
			}
			*target = append(*target, check)
			// Drilldown URL on its own indented line under each failure.
			// Lets the reader copy/click the build log without opening a
			// separate view; mirrors gplm's "→ <url>" pattern.
			if checkUrl != "" {
				urlLine := lipgloss.NewStyle().
					Foreground(sidebar.ctx.Theme.FaintText).
					PaddingLeft(8).
					Render("→ " + checkUrl)
				*target = append(*target, urlLine)
			}
		default:
			rest = append(rest, check)
		}
	}

	// Check for required status checks that haven't been reported yet
	branchRules := sidebar.pr.Data.Primary.Repository.BranchProtectionRules.Nodes
	if len(branchRules) > 0 {
		for _, requiredContext := range branchRules[0].RequiredStatusCheckContexts {
			contextName := string(requiredContext)
			if !reportedChecks[contextName] {
				// Required check hasn't been reported yet
				check := lipgloss.JoinHorizontal(
					lipgloss.Top,
					sidebar.ctx.Styles.Common.WaitingGlyph,
					" ",
					contextName,
				)
				pending = append(pending, check)
			}
		}
	}

	if len(awaitingApproval)+len(pending)+len(waiting)+len(failures)+len(optionalFailures)+len(rest) == 0 {
		return lipgloss.JoinVertical(
			lipgloss.Left,
			title,
			lipgloss.NewStyle().
				Italic(true).
				PaddingLeft(2).
				Width(sidebar.getIndentedContentWidth()).
				Render("No checks to display..."),
		)
	}

	parts := make([]string, 0)

	// Show awaiting approval workflows first
	if len(awaitingApproval) > 0 {
		sectionHeader := lipgloss.NewStyle().
			Bold(true).
			Foreground(sidebar.ctx.Theme.WarningText).
			Render(fmt.Sprintf("Awaiting Approval (%d)", len(awaitingApproval)))
		parts = append(parts, sectionHeader)
		parts = append(parts, awaitingApproval...)
		parts = append(parts, "") // spacing
	}

	// Show pending workflows
	if len(pending) > 0 {
		sectionHeader := lipgloss.NewStyle().
			Bold(true).
			Foreground(sidebar.ctx.Theme.WarningText).
			Render(fmt.Sprintf("Pending (%d)", len(pending)))
		parts = append(parts, sectionHeader)
		parts = append(parts, pending...)
		parts = append(parts, "") // spacing
	}

	parts = append(parts, failures...)
	parts = append(parts, optionalFailures...)
	parts = append(parts, waiting...)
	parts = append(parts, rest...)

	return lipgloss.JoinVertical(
		lipgloss.Left,
		title,
		lipgloss.NewStyle().PaddingLeft(2).Width(sidebar.getIndentedContentWidth()).Render(
			lipgloss.JoinVertical(lipgloss.Left, parts...)),
	)
}

type checksStats struct {
	succeeded        int
	neutral          int
	failed           int // required checks only
	failedOptional   int // failing checks that do not block the merge
	skipped          int
	inProgress       int
	awaitingApproval int
}

func (m *Model) getStatusCheckRollupStats(rollup data.StatusCheckRollupStats) checksStats {
	var res checksStats
	allChecks := make([]data.ContextCountByState, 0)
	allChecks = append(allChecks, rollup.Contexts.CheckRunCountsByState...)
	allChecks = append(allChecks, rollup.Contexts.StatusContextCountsByState...)

	for _, count := range allChecks {
		state := string(count.State)
		if ghchecks.IsStatusWaiting(state) {
			res.inProgress += int(count.Count)
		} else if ghchecks.IsConclusionAFailure(state) {
			res.failed += int(count.Count)
		} else if ghchecks.IsConclusionASkip(state) {
			res.skipped += int(count.Count)
		} else if ghchecks.IsConclusionNeutral(state) {
			res.neutral += int(count.Count)
		} else if ghchecks.IsConclusionASuccess(state) {
			res.succeeded += int(count.Count)
		}
	}

	return res
}

func (m *Model) getChecksStats() checksStats {
	var res checksStats
	commits := m.pr.Data.Enriched.Commits.Nodes
	if len(commits) == 0 {
		return res
	}

	lastCommit := commits[0]

	// Walk the actual node list (with the same dedup the renderer uses)
	// rather than summing CheckRunCountsByState + StatusContextCountsByState.
	// Those aggregates double-count when a check appears in both CheckRun
	// and StatusContext form — exactly what Jenkins does for FI sub-jobs,
	// which led to "2 failing" when only 1 had failed.
	nodes := lastCommit.Commit.StatusCheckRollup.Contexts.Nodes
	authStates := m.authoritativeCheckCategories()
	optional := m.optionalCheckNames()

	// Pre-pass: identify FI sub-jobs (mirrors the renderer's fiSubJobNames
	// set). Their parent "FI Tests" CheckRun is dropped from counts since
	// each sub-job is counted individually below.
	fiSubJobNames := make(map[string]bool)
	for _, node := range nodes {
		if node.Typename != "CheckRun" {
			continue
		}
		if subJobs, _ := parseFITests(node.CheckRun, authStates); len(subJobs) > 0 {
			for _, j := range subJobs {
				fiSubJobNames[j.Name] = true
				switch j.Category {
				case CheckFailure:
					if optional[j.Name] {
						res.failedOptional++
					} else {
						res.failed++
					}
				case CheckWaiting:
					res.inProgress++
				case CheckSuccess:
					res.succeeded++
				}
			}
		}
	}

	// Main pass: dedup by check name (CheckRun and StatusContext can mirror
	// each other for the same check) and skip both the FI Tests aggregate
	// and per-sub-job duplicates.
	seen := make(map[string]bool)
	for _, node := range nodes {
		var name, state string
		switch node.Typename {
		case "CheckRun":
			cr := node.CheckRun
			name = string(cr.Name)
			if name == fiTestCheckName && len(fiSubJobNames) > 0 {
				continue
			}
			if fiSubJobNames[name] {
				continue
			}
			if seen[name] {
				continue
			}
			if ghchecks.IsStatusWaiting(string(cr.Status)) {
				state = string(cr.Status)
			} else {
				state = string(cr.Conclusion)
			}
		case "StatusContext":
			sc := node.StatusContext
			name = string(sc.Context)
			if fiSubJobNames[name] {
				continue
			}
			if seen[name] {
				continue
			}
			state = string(sc.State)
		default:
			continue
		}
		seen[name] = true
		switch {
		case ghchecks.IsStatusWaiting(state):
			res.inProgress++
		case ghchecks.IsConclusionAFailure(state):
			if optional[name] {
				res.failedOptional++
			} else {
				res.failed++
			}
		case ghchecks.IsConclusionASkip(state):
			res.skipped++
		case ghchecks.IsConclusionNeutral(state):
			res.neutral++
		case ghchecks.IsConclusionASuccess(state):
			res.succeeded++
		}
	}

	// Count check suites that don't appear in statusCheckRollup. A suite
	// with a non-empty conclusion has FINISHED — even if its `status`
	// field still says QUEUED/PENDING/WAITING (which happens when GitHub
	// returns slightly inconsistent state after a workflow completes).
	// Without the conclusion guard, post-completion suites get phantom-
	// counted as "in progress" even though their CheckRuns already
	// reported success/failure and were tallied in the main pass above.
	for _, suite := range lastCommit.Commit.CheckSuites.Nodes {
		if suite.Conclusion == "ACTION_REQUIRED" {
			res.awaitingApproval++
			continue
		}
		if suite.Conclusion != "" {
			continue // suite is done; its CheckRuns were already counted
		}
		// Skip integration-subscription suites (Cursor, Figma, etc.) that
		// register a CheckSuite per commit but never run checks. They sit
		// at status=QUEUED forever with zero CheckRuns. GitHub's web UI
		// hides them; we should too, otherwise the "in progress" stat is
		// permanently inflated by the number of installed-but-passive
		// GitHub Apps in the repo.
		if suite.CheckRuns.TotalCount == 0 {
			continue
		}
		if suite.Status == "QUEUED" || suite.Status == "PENDING" || suite.Status == "WAITING" {
			res.inProgress++
		}
	}

	return res
}

// notRequiredHereNames returns the names of checks GitHub says do not block this PR's merge
// into its base. A check missing from the rollup counts as required.
func (m *Model) notRequiredHereNames() map[string]bool {
	names := make(map[string]bool)
	commits := m.pr.Data.Enriched.Commits.Nodes
	if len(commits) == 0 {
		return names
	}
	for _, node := range commits[0].Commit.StatusCheckRollup.Contexts.Nodes {
		switch node.Typename {
		case "CheckRun":
			if !bool(node.CheckRun.IsRequired) {
				names[string(node.CheckRun.Name)] = true
			}
		case "StatusContext":
			if !bool(node.StatusContext.IsRequired) {
				names[string(node.StatusContext.Context)] = true
			}
		}
	}
	return names
}

// deferredRequiredNames returns the checks that do not block this PR but will once it
// reaches the default branch. That happens for a PR stacked on another PR: no ruleset covers
// its base, so GitHub reports every check as not required.
func (m *Model) deferredRequiredNames() map[string]bool {
	deferred := make(map[string]bool)
	enriched := &m.pr.Data.Enriched
	defaultName := enriched.DefaultBranch.Name()
	if defaultName == "" || enriched.BaseRefName == defaultName {
		return deferred
	}
	onDefault := enriched.DefaultBranch.RequiredChecks()
	for name := range m.notRequiredHereNames() {
		if onDefault[name] {
			deferred[name] = true
		}
	}
	return deferred
}

// optionalCheckNames returns the names of checks that block neither this PR nor the default
// branch it is headed for.
func (m *Model) optionalCheckNames() map[string]bool {
	optional := m.notRequiredHereNames()
	for name := range m.deferredRequiredNames() {
		delete(optional, name)
	}
	return optional
}

// deferredRequiredTail marks a failing check that does not block this PR yet but will block
// on the default branch.
func (m *Model) deferredRequiredTail(name string) string {
	if !m.deferredRequiredNames()[name] {
		return ""
	}
	return "  " + lipgloss.NewStyle().Foreground(m.ctx.Theme.ErrorText).
		Render("(required on "+m.pr.Data.Enriched.DefaultBranch.Name()+")")
}

func (m *Model) numRequestedReviewOwners() int {
	numOwners := 0

	for _, node := range m.pr.Data.Primary.ReviewRequests.Nodes {
		if node.AsCodeOwner {
			numOwners++
		}
	}

	return numOwners
}
