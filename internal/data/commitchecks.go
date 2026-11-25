package data

import (
	"context"
	"fmt"
	"time"

	graphql "github.com/cli/shurcooL-graphql"
	"github.com/shurcooL/githubv4"

	"github.com/dlvhdr/gh-dash/v4/internal/cachedaemon"
)

// CommitChecks is the full check data of one commit, in the shape of the PR's
// last commit so the Checks tab's logic can judge it.
type CommitChecks struct {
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
}

// FetchCommitChecks fetches the checks of one commit of a PR, with whether
// each blocks that PR's merge. The Commits tab lists a rollup for every commit
// but GitHub's rollup fails when any check fails, required or not; this is
// what tells the two apart for commits other than the last. A shared copy no
// older than maxAge will do.
func FetchCommitChecks(
	owner, name, oid string, prNumber int, maxAge time.Duration,
) (CommitChecks, error) {
	if client == nil {
		var err error
		client, err = newGraphQLClient()
		if err != nil {
			return CommitChecks{}, err
		}
	}

	var q struct {
		Repository struct {
			Object struct {
				Commit CommitChecks `graphql:"... on Commit"`
			} `graphql:"object(oid: $oid)"`
		} `graphql:"repository(owner: $owner, name: $name)"`
	}
	vars := map[string]any{
		"owner":    graphql.String(owner),
		"name":     graphql.String(name),
		"oid":      githubv4.GitObjectID(oid),
		"prNumber": githubv4.Int(prNumber),
	}
	ctx := cachedaemon.WithMaxAge(context.Background(), maxAge)
	if err := client.QueryWithContext(ctx, "FetchCommitChecks", &q, vars); err != nil {
		return CommitChecks{}, fmt.Errorf("fetching checks of %s: %w", oid, err)
	}
	return q.Repository.Object.Commit, nil
}

// WithCommitChecks is a copy of the PR data whose last commit is c, so code
// that judges the last commit's checks can judge another. The commit's check
// suites are left out: only a PR's latest commit has workflows still to run.
func (e EnrichedPullRequestData) WithCommitChecks(c CommitChecks) EnrichedPullRequestData {
	nodes := make([]struct {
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
			CheckSuites CheckSuites `graphql:"checkSuites(last: 20)"`
		}
	}, 1)
	nodes[0].Commit.CommitUrl = c.CommitUrl
	nodes[0].Commit.StatusCheckRollup = c.StatusCheckRollup
	e.Commits.Nodes = nodes
	return e
}
