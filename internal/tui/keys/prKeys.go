package keys

import (
	"fmt"

	"charm.land/bubbles/v2/key"
	log "charm.land/log/v2"

	"github.com/dlvhdr/gh-dash/v4/internal/config"
)

type PRKeyMap struct {
	PrevSidebarTab           key.Binding
	NextSidebarTab           key.Binding
	Approve                  key.Binding
	Assign                   key.Binding
	Unassign                 key.Binding
	Label                    key.Binding
	Comment                  key.Binding
	Diff                     key.Binding
	Checkout                 key.Binding
	Close                    key.Binding
	SummaryViewMore          key.Binding
	Ready                    key.Binding
	Merge                    key.Binding
	Update                   key.Binding
	ApproveWorkflows         key.Binding
	ToggleSmartFiltering     key.Binding
	ViewIssues               key.Binding
	OpenFirstFailed          key.Binding
	RerunFailedChecks        key.Binding
	JenkinsRerun             key.Binding
	AIReview                 key.Binding
	ReviewThreadReply        key.Binding
	ReviewThreadReplyResolve key.Binding
	ResolveThread            key.Binding
	NextReviewThread         key.Binding
	PrevReviewThread         key.Binding
	RequestReview            key.Binding
}

var PRKeys = PRKeyMap{
	PrevSidebarTab: key.NewBinding(
		key.WithKeys("["),
		key.WithHelp("[", "previous sidebar tab"),
	),
	NextSidebarTab: key.NewBinding(
		key.WithKeys("]"),
		key.WithHelp("]", "next sidebar tab"),
	),
	Approve: key.NewBinding(
		key.WithKeys("v"),
		key.WithHelp("v", "approve"),
	),
	Assign: key.NewBinding(
		key.WithKeys("a"),
		key.WithHelp("a", "assign"),
	),
	Unassign: key.NewBinding(
		key.WithKeys("A"),
		key.WithHelp("A", "unassign"),
	),
	Label: key.NewBinding(
		key.WithKeys("L"),
		key.WithHelp("L", "label"),
	),
	Comment: key.NewBinding(
		key.WithKeys("c"),
		key.WithHelp("c", "comment"),
	),
	Diff: key.NewBinding(
		key.WithKeys("d"),
		key.WithHelp("d", "diff"),
	),
	Checkout: key.NewBinding(
		key.WithKeys("C", "space"),
		key.WithHelp("C/Space", "checkout"),
	),
	// Closes an open PR and reopens a closed one (see prCloseAction in ui.go).
	Close: key.NewBinding(
		key.WithKeys("x"),
		key.WithHelp("x", "close / reopen"),
	),
	SummaryViewMore: key.NewBinding(
		key.WithKeys("e"),
		key.WithHelp("e", "expand description"),
	),
	// Marks a draft ready for review and a ready PR back as draft.
	Ready: key.NewBinding(
		key.WithKeys("W"),
		key.WithHelp("W", "ready for review / back to draft"),
	),
	Merge: key.NewBinding(
		key.WithKeys("m"),
		key.WithHelp("m", "merge"),
	),
	Update: key.NewBinding(
		key.WithKeys("u"),
		key.WithHelp("u", "update pr from base branch"),
	),
	ApproveWorkflows: key.NewBinding(
		key.WithKeys("V"),
		key.WithHelp("V", "approve fork PRs"),
	),
	ToggleSmartFiltering: key.NewBinding(
		key.WithKeys("t"),
		key.WithHelp("t", "toggle smart filtering"),
	),
	ViewIssues: key.NewBinding(
		key.WithKeys("s"),
		key.WithHelp("s", "switch view"),
	),
	OpenFirstFailed: key.NewBinding(
		key.WithKeys("O"),
		key.WithHelp("O", "open first failed check"),
	),
	RerunFailedChecks: key.NewBinding(
		key.WithKeys("f"),
		key.WithHelp("f", "rerun failed checks"),
	),
	JenkinsRerun: key.NewBinding(
		key.WithKeys("J"),
		key.WithHelp("J", "trigger Jenkins rerun"),
	),
	AIReview: key.NewBinding(
		key.WithKeys("i"),
		key.WithHelp("i", "ai review"),
	),
	// Works only when the prview is in fullscreen on the Activity tab with a
	// focused thread (see ui.go). Lowercase r stays Refresh in every view.
	ReviewThreadReply: key.NewBinding(
		key.WithKeys("R"),
		key.WithHelp("R", "reply to review thread"),
	),
	// ctrl+r replies to and resolves the focused thread in one motion, in the
	// same fullscreen/Activity/focused-thread scope as R (see ui.go).
	ReviewThreadReplyResolve: key.NewBinding(
		key.WithKeys("ctrl+r"),
		key.WithHelp("ctrl+r", "reply and resolve thread"),
	),
	// z resolves the focused thread, or unresolves it when it is resolved, in the
	// same fullscreen/Activity/focused-thread scope as R (see ui.go).
	ResolveThread: key.NewBinding(
		key.WithKeys("z"),
		key.WithHelp("z", "resolve / unresolve thread"),
	),
	NextReviewThread: key.NewBinding(
		key.WithKeys("n"),
		key.WithHelp("n", "next review thread"),
	),
	PrevReviewThread: key.NewBinding(
		key.WithKeys("N"),
		key.WithHelp("N", "previous review thread"),
	),
	// Repurposes universal `p` (TogglePreview) in the PR list with a row and on a
	// PR opened from a notification. Mnemonic: "people". Wired in ui.go to fire
	// BEFORE TogglePreview; ctrl+p still toggles the preview there.
	RequestReview: key.NewBinding(
		key.WithKeys("p"),
		key.WithHelp("p", "request review (people)"),
	),
}

// PRFullHelp returns the PR-view bindings grouped into functional columns:
// review/people, state/checks, and navigate/filter. Each inner slice renders as
// one help column.
func PRFullHelp() [][]key.Binding {
	return [][]key.Binding{
		// Review & people
		{
			PRKeys.Approve,
			PRKeys.RequestReview,
			PRKeys.Comment,
			PRKeys.Label,
			PRKeys.Assign,
			PRKeys.Unassign,
			PRKeys.ReviewThreadReply,
			PRKeys.ReviewThreadReplyResolve,
			PRKeys.ResolveThread,
			PRKeys.NextReviewThread,
			PRKeys.PrevReviewThread,
		},
		// State & checks
		{
			PRKeys.Merge,
			PRKeys.Update,
			PRKeys.Close,
			PRKeys.Ready,
			PRKeys.Checkout,
			PRKeys.OpenFirstFailed,
			PRKeys.RerunFailedChecks,
			PRKeys.JenkinsRerun,
			PRKeys.AIReview,
			PRKeys.ApproveWorkflows,
		},
		// Navigate & filter
		{
			PRKeys.PrevSidebarTab,
			PRKeys.NextSidebarTab,
			PRKeys.Diff,
			PRKeys.SummaryViewMore,
			PRKeys.ToggleSmartFiltering,
			PRKeys.ViewIssues,
		},
	}
}

func rebindPRKeys(keys []config.Keybinding) error {
	CustomPRBindings = []key.Binding{}

	for _, prKey := range keys {
		if prKey.Builtin == "" {
			// Handle custom commands
			if prKey.Command != "" {
				name := prKey.Name
				if prKey.Name == "" {
					name = config.TruncateCommand(prKey.Command)
				}

				customBinding := key.NewBinding(
					key.WithKeys(prKey.Key),
					key.WithHelp(prKey.Key, name),
				)

				CustomPRBindings = append(CustomPRBindings, customBinding)
			}
			continue
		}

		if isRetiredBuiltin("pr", prKey.Builtin) {
			continue
		}

		log.Debug("Rebinding PR key", "builtin", prKey.Builtin, "key", prKey.Key)

		var key *key.Binding

		switch prKey.Builtin {
		case "prevSidebarTab":
			key = &PRKeys.PrevSidebarTab
		case "nextSidebarTab":
			key = &PRKeys.NextSidebarTab
		case "approve":
			key = &PRKeys.Approve
		case "assign":
			key = &PRKeys.Assign
		case "unassign":
			key = &PRKeys.Unassign
		case "label":
			key = &PRKeys.Label
		case "comment":
			key = &PRKeys.Comment
		case "diff":
			key = &PRKeys.Diff
		case "checkout":
			key = &PRKeys.Checkout
		case "close":
			key = &PRKeys.Close
		case "ready":
			key = &PRKeys.Ready
		case "merge":
			key = &PRKeys.Merge
		case "update":
			key = &PRKeys.Update
		case "approveWorkflows":
			key = &PRKeys.ApproveWorkflows
		case "viewIssues":
			key = &PRKeys.ViewIssues
		case "summaryViewMore":
			key = &PRKeys.SummaryViewMore
		case "openFirstFailed":
			key = &PRKeys.OpenFirstFailed
		case "rerunFailedChecks":
			key = &PRKeys.RerunFailedChecks
		case "jenkinsRerun":
			key = &PRKeys.JenkinsRerun
		case "aiReview":
			key = &PRKeys.AIReview
		case "reviewThreadReply":
			key = &PRKeys.ReviewThreadReply
		case "reviewThreadReplyResolve":
			key = &PRKeys.ReviewThreadReplyResolve
		case "resolveThread":
			key = &PRKeys.ResolveThread
		default:
			return fmt.Errorf("unknown built-in pr key: '%s'", prKey.Builtin)
		}

		helpDesc := key.Help().Desc
		if prKey.Name != "" {
			helpDesc = prKey.Name
		}
		applyRebind(key, prKey, helpDesc)
	}

	return nil
}
