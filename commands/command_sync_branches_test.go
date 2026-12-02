package commands

import (
	"bytes"
	"log/slog"
	"os"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"

	"github.com/slackhq/gh-stacked-diff/v2/gitutil"
	"github.com/slackhq/gh-stacked-diff/v2/interactive"
	"github.com/slackhq/gh-stacked-diff/v2/templates"
	"github.com/slackhq/gh-stacked-diff/v2/testutil"
	"github.com/slackhq/gh-stacked-diff/v2/util"
)

func TestSdSyncBranches_DraftBranch_RecreatesFromOriginMain(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	// Add "first" commit and create PR branch
	testutil.CommitFileChange("first", "file1", "original")
	testParseArguments("new", "1")

	// Amend the commit on main so its diff differs from the branch
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~1")
	testutil.CommitFileChange("first", "file1", "amended")

	allCommits := templates.GetAllCommits()

	// Mock PR status as draft
	testExecutor.SetResponse("isDraft,true\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,BLOCKED",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	// Select the commit in the update dialog (enter selects current row and confirms)
	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))

	testParseArguments("sync-branches")

	// Verify branch was updated with the amended commit
	branchFileContent := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", allCommits[0].Branch+":file1")
	assert.Equal("amended", branchFileContent)
}

func TestSdSyncBranches_NonDraftBranch_MergesOriginBranch(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	// Add "first" commit and create PR branch
	testutil.CommitFileChange("first", "file1", "original")
	testParseArguments("new", "1")

	allCommits := templates.GetAllCommits()

	// Push a new commit to a different file on origin/branch (simulates review fixup pushed remotely)
	gitutil.GitSwitch(allCommits[0].Branch)
	testutil.CommitFileChange("fixup", "file2", "review-fix")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", allCommits[0].Branch)
	// Reset local branch back so it diverges from origin
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--hard", "HEAD~1")
	gitutil.GitSwitch(gitutil.GetLocalMainBranchOrDie())

	// Amend the commit on main so its diff differs from the branch
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~1")
	testutil.CommitFileChange("first", "file1", "amended")

	// Mock PR status as NOT draft
	testExecutor.SetResponse("isDraft,false\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,CLEAN",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	// Select the commit in the update dialog
	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))

	testParseArguments("sync-branches")

	// Verify origin/branch changes were merged in (file2 from the remote fixup)
	branchFile2Content := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", allCommits[0].Branch+":file2")
	assert.Equal("review-fix", branchFile2Content)

	// Verify the commit diff was applied (file1 has the amended content)
	branchFile1Content := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", allCommits[0].Branch+":file1")
	assert.Equal("amended", branchFile1Content)
}

func TestSdSyncBranches_BranchAlreadyInSync_SkipsDialog(t *testing.T) {
	assert := assert.New(t)
	_ = testutil.InitTest(t, slog.LevelError)

	testutil.AddCommit("first", "file1")
	testParseArguments("new", "1")

	allCommits := templates.GetAllCommits()

	// No SendToProgram needed — dialog should not appear since diffs match

	testParseArguments("sync-branches")

	// Verify branch still exists unchanged
	branches := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "branch")
	assert.Contains(branches, allCommits[0].Branch)
}

func TestSdSyncBranches_LocalInSyncButRemoteBehind_PushesOnly(t *testing.T) {
	assert := assert.New(t)
	_ = testutil.InitTest(t, slog.LevelError)

	// Add "first" commit and create PR branch
	testutil.CommitFileChange("first", "file1", "original")
	testParseArguments("new", "1")

	allCommits := templates.GetAllCommits()
	mainBranch := gitutil.GetLocalMainBranchOrDie()

	// Amend the local branch commit to change its hash while keeping the same diff.
	// This simulates the local branch having been updated but not pushed.
	gitutil.GitSwitch(allCommits[0].Branch)
	util.ExecuteOrDie(util.ExecuteOptions{
		EnvironmentVariables: []string{"GIT_COMMITTER_DATE=2020-01-01T00:00:00"},
	}, "git", "commit", "--amend", "--no-edit", "--date=2020-01-01T00:00:00")
	gitutil.GitSwitch(mainBranch)

	// Verify precondition: local and remote branch tips differ
	localTip := strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rev-parse", allCommits[0].Branch))
	remoteTip := strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rev-parse", "origin/"+allCommits[0].Branch))
	assert.NotEqual(localTip, remoteTip, "precondition: local and remote branch tips should differ")

	// Select the commit in the dialog
	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))

	testParseArguments("sync-branches")

	// Verify origin/branch was updated to match local branch (pushed)
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "fetch", "origin", allCommits[0].Branch)
	remoteTipAfter := strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rev-parse", "origin/"+allCommits[0].Branch))
	assert.Equal(localTip, remoteTipAfter, "remote branch should match local branch after push")

	// Verify we're back on main
	currentBranch := strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rev-parse", "--abbrev-ref", "HEAD"))
	assert.Equal(mainBranch, currentBranch)
}

func TestSdSyncBranches_UserCancels_NoBranchUpdate(t *testing.T) {
	assert := assert.New(t)
	_ = testutil.InitTest(t, slog.LevelError)

	// Add "first" commit and create PR branch
	testutil.CommitFileChange("first", "file1", "original")
	testParseArguments("new", "1")

	// Amend the commit on main so its diff differs from the branch
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~1")
	testutil.CommitFileChange("first", "file1", "amended")

	allCommits := templates.GetAllCommits()
	branchLogBefore := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "log", "--format=%H", allCommits[0].Branch)

	// Cancelling the dialog exits cleanly (via appConfig.Exit(0), which the test
	// harness turns into a panic). Verify the branch is left unchanged.
	defer func() {
		_ = recover()
		branchLogAfter := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "log", "--format=%H", allCommits[0].Branch)
		assert.Equal(branchLogBefore, branchLogAfter)
	}()

	// User cancels the dialog
	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEsc))

	testParseArguments("sync-branches")
}

func TestSdSyncBranches_NoCommitsAhead_LogsAndReturns(t *testing.T) {
	_ = testutil.InitTest(t, slog.LevelError)

	// No commits ahead of origin/main, so nothing to do
	out := testParseArguments("--log-level", "info", "sync-branches")
	assert.Contains(t, out, "No commits ahead of origin/")
}

func TestSdSyncBranches_NonDraftMergeConflict_AppliesCommitDiff(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	// Set up base file in origin/main
	testutil.CommitFileChange("add-file1", "file1", "base")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", gitutil.GetLocalMainBranchOrDie())

	// Add an intermediate commit (so cherry-pick produces a different hash)
	testutil.AddCommit("commit-a", "file2")
	// Create the commit that modifies file1 and create PR branch
	testutil.CommitFileChange("commit-b", "file1", "original")
	testParseArguments("new", "1")

	allCommits := templates.GetAllCommits()

	// Simulate a reviewer pushing a fixup to the PR branch on origin
	gitutil.GitSwitch(allCommits[0].Branch)
	testutil.CommitFileChange("reviewer-fixup", "file1", "review-change")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", allCommits[0].Branch)
	gitutil.GitSwitch(gitutil.GetLocalMainBranchOrDie())

	// Advance origin/main with a conflicting change to file1
	testutil.CommitFileChange("origin-advance", "file1", "origin-content")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", gitutil.GetLocalMainBranchOrDie())

	// Amend the commit on main so its diff differs from the branch
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~1")
	testutil.CommitFileChange("commit-b", "file1", "my-amended-content")

	allCommits = templates.GetAllCommits()

	// Mock PR status as NOT draft
	testExecutor.SetResponse("isDraft,false\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,CLEAN",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))

	testParseArguments("sync-branches")

	// Merge conflict in file1 is resolved (file1 is in commit diff), then cherry-pick applies amended content
	branchFileContent := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", allCommits[0].Branch+":file1")
	assert.Equal("my-amended-content", branchFileContent)

	// Verify it's a merge commit (merge succeeded, not rebase fallback)
	branchLog := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "log", "--format=%s", allCommits[0].Branch)
	assert.Contains(branchLog, "Merge")
}

func TestSdSyncBranches_NonDraftMergeConflictInUnrelatedFile_FallsBackToRebase(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	// Set up base files in origin/main
	testutil.CommitFileChange("add-file1", "file1", "base")
	testutil.CommitFileChange("add-file2", "file2", "base2")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", gitutil.GetLocalMainBranchOrDie())

	// Add an intermediate commit that modifies file2 (so mergeBase includes file2 changes)
	testutil.CommitFileChange("intermediate", "file2", "intermediate-content")
	// Create a commit that only modifies file1 (not file2)
	testutil.CommitFileChange("commit-b", "file1", "my-content")
	testParseArguments("new", "1")

	allCommits := templates.GetAllCommits()

	// Simulate a reviewer pushing a conflicting change to file2 on the PR branch.
	// The branch was created from mergeBase (add-file2) so it has file2="base2".
	// The reviewer changes it to something that will conflict with "intermediate-content".
	gitutil.GitSwitch(allCommits[0].Branch)
	testutil.CommitFileChange("reviewer-fixup", "file2", "branch-file2-content")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", allCommits[0].Branch)
	gitutil.GitSwitch(gitutil.GetLocalMainBranchOrDie())

	// Advance origin/main so mergeBase stays at "commit-b" level
	testutil.CommitFileChange("origin-advance", "file3", "other")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", gitutil.GetLocalMainBranchOrDie())

	// Amend the commit on main so the diff differs from the branch
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~1")
	testutil.CommitFileChange("commit-b", "file1", "my-amended-content")

	allCommits = templates.GetAllCommits()

	// Mock PR status as NOT draft
	testExecutor.SetResponse("isDraft,false\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,CLEAN",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))

	testParseArguments("sync-branches")

	// Should have fallen back to rebase - branch has amended content but no merge commit
	branchFileContent := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", allCommits[0].Branch+":file1")
	assert.Equal("my-amended-content", branchFileContent)

	// Verify it's NOT a merge commit (rebase creates a linear history)
	branchLog := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "log", "--format=%s", allCommits[0].Branch)
	assert.NotContains(branchLog, "Merge")
}

func TestSdSyncBranches_CherryPickFails_SkipsBranch(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	// Create an initial file so we can cause a conflict
	testutil.CommitFileChange("setup", "file1", "base-content")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", gitutil.GetLocalMainBranchOrDie())

	// Create a commit that modifies file1
	testutil.CommitFileChange("first", "file1", "commit-content")
	testParseArguments("new", "1")

	// Push a conflicting change to origin/main so cherry-pick onto mergeBase will conflict
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--hard", "HEAD~1")
	testutil.CommitFileChange("conflicting", "file1", "conflicting-content")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", gitutil.GetLocalMainBranchOrDie())

	// Recreate our commit on top
	testutil.CommitFileChange("first", "file1", "commit-content-v2")

	// Mock PR status as draft
	testExecutor.SetResponse("isDraft,true\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,BLOCKED",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))

	testParseArguments("sync-branches")

	// Verify we're back on main (command didn't panic)
	currentBranch := strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rev-parse", "--abbrev-ref", "HEAD"))
	assert.Equal(gitutil.GetLocalMainBranchOrDie(), currentBranch)
}

func TestSdSyncBranches_CommitWithoutBranch_IsSkipped(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	// Create a commit WITH a PR branch
	testutil.CommitFileChange("with-branch", "file1", "original")
	testParseArguments("new", "1")

	// Create a second commit WITHOUT a PR branch (no `sd new`)
	testutil.CommitFileChange("no-branch", "file2", "content")

	allCommits := templates.GetAllCommits()
	// allCommits[0] = "no-branch" (newest, no PR), allCommits[1] = "with-branch" (has PR)
	branchedCommit := allCommits[1]

	// Amend the branched commit so its diff differs from the branch
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~2")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "file2")
	testutil.CommitFileChange("with-branch", "file1", "amended")
	testutil.CommitFileChange("no-branch", "file2", "content-changed")

	// Mock PR status as draft for the branched commit
	testExecutor.SetResponse("isDraft,true\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,BLOCKED",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	// Only the branched commit is selectable, so enter selects it and confirms
	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))

	testParseArguments("sync-branches")

	// Verify the branched commit was updated with the amended content
	branchFileContent := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", branchedCommit.Branch+":file1")
	assert.Equal("amended", branchFileContent)

	// Verify no branch exists for the branchless commit
	branches := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "branch")
	assert.NotContains(branches, "no-branch")
}

func TestSdSyncBranches_BranchDiffMatchesButBehindMain_IsSelectable(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	mainBranch := gitutil.GetLocalMainBranchOrDie()

	// Step 1: Create the "first" commit and its PR branch.
	// origin/main is still at the initial commit (A), so the branch is based at A.
	//   origin/main: A
	//   local main:  A -> B ("first")
	//   branch:      A -> D (cherry-pick of B)
	testutil.CommitFileChange("first", "file1", "original")
	testParseArguments("new", "1")
	branchName := templates.GetAllCommits()[0].Branch

	// Step 2: Advance origin/main to Z via a side path that does NOT include B.
	// This simulates a colleague pushing an unrelated commit to origin/main.
	//   origin/main after: A -> Z ("unrelated", no file1)
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "checkout", "-b", "tmp-advance", "HEAD~1")
	testutil.CommitFileChange("unrelated", "file2", "unrelated-content")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", "tmp-advance:"+mainBranch)
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "checkout", mainBranch)
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "branch", "-D", "tmp-advance")

	// Step 3: Fetch and rebase local main onto origin/main (simulates `sd rebase-main`).
	// B (adds file1) replays on top of Z, producing E.
	//   origin/main: A -> Z
	//   local main:  A -> Z -> E (rebased "first", adds file1 with "original")
	//   branch:      A -> D (still based at A, not updated yet)
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "fetch", "origin")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rebase", "origin/"+mainBranch)

	// Verify preconditions (state is as expected):
	//   commitDiff(E) = adds file1 with "original"
	//   branchDiff(D from merge-base=A) = adds file1 with "original"
	//   → branchNeedsUpdate condition 1 = false (diffs match)
	//   mainMergeBase = merge-base(origin/main=Z, local-main=E) = Z
	//   IsAncestor(Z, D): Z is NOT in D's ancestry (D's parent is A)
	//   → branchNeedsUpdate condition 2 = true → branch is selectable

	// Mock PR status as draft
	testExecutor.SetResponse("isDraft,true\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,BLOCKED",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	// Select the commit in the update dialog
	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))

	testParseArguments("sync-branches")

	// Verify branch was updated: parent should now be origin/main tip (Z = merge-base).
	// updateWithRebase does: git branch -f branch Z, then cherry-pick E onto Z.
	originMainTip := strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rev-parse", "origin/"+mainBranch))
	branchParent := strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rev-parse", branchName+"^1"))
	assert.Equal(originMainTip, branchParent, "branch parent should be origin/main tip (Z) after update")

	// And file1 still has the original content (diff was preserved via cherry-pick)
	branchFileContent := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", branchName+":file1")
	assert.Equal("original", branchFileContent)
}

func TestSdSyncBranches_CommandLineListIndicator_UpdatesBranchWithoutDialog(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	// Add "first" commit and create PR branch
	testutil.CommitFileChange("first", "file1", "original")
	testParseArguments("new", "1")

	// Amend the commit on main so its diff differs from the branch
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~1")
	testutil.CommitFileChange("first", "file1", "amended")

	allCommits := templates.GetAllCommits()

	// Mock PR status as draft
	testExecutor.SetResponse("isDraft,true\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,BLOCKED",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	// No SendToProgram — the list indicator "1" selects the branch non-interactively
	testParseArguments("sync-branches", "1")

	// Verify branch was updated with the amended commit
	branchFileContent := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", allCommits[0].Branch+":file1")
	assert.Equal("amended", branchFileContent)
}

func TestSdSyncBranches_CommandLineCommitIndicator_UpdatesBranch(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	// Add "first" commit and create PR branch
	testutil.CommitFileChange("first", "file1", "original")
	testParseArguments("new", "1")

	// Amend the commit on main so its diff differs from the branch
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~1")
	testutil.CommitFileChange("first", "file1", "amended")

	allCommits := templates.GetAllCommits()

	// Mock PR status as draft
	testExecutor.SetResponse("isDraft,true\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,BLOCKED",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	testParseArguments("sync-branches", "--indicator", "commit", allCommits[0].Commit)

	// Verify branch was updated with the amended commit
	branchFileContent := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", allCommits[0].Branch+":file1")
	assert.Equal("amended", branchFileContent)
}

func TestSdSyncBranches_CommandLineIndicatorAlreadyInSync_SkipsWithLog(t *testing.T) {
	assert := assert.New(t)
	_ = testutil.InitTest(t, slog.LevelError)

	// Branch is created and stays in sync (no amend)
	testutil.AddCommit("first", "file1")
	testParseArguments("new", "1")

	allCommits := templates.GetAllCommits()
	branchLogBefore := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "log", "--format=%H", allCommits[0].Branch)

	out := testParseArguments("--log-level", "info", "sync-branches", "1")
	assert.Contains(out, "already in sync")

	// Verify branch is unchanged
	branchLogAfter := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "log", "--format=%H", allCommits[0].Branch)
	assert.Equal(branchLogBefore, branchLogAfter)
}

func TestSdSyncBranches_CommandLineIndicatorNoPrBranch_Panics(t *testing.T) {
	assert := assert.New(t)
	_ = testutil.InitTest(t, slog.LevelError)

	// Commit WITH a PR branch (so there is something ahead of origin/main)
	testutil.CommitFileChange("with-branch", "file1", "original")
	testParseArguments("new", "1")

	// Commit WITHOUT a PR branch, referenced by list index 1 (newest)
	testutil.CommitFileChange("no-branch", "file2", "content")

	defer func() {
		r := recover()
		assert.NotNil(r, "expected panic for commit with no PR branch")
	}()

	testParseArguments("sync-branches", "1")
	assert.Fail("did not panic for commit with no PR branch")
}

func TestSdSyncBranches_MultipleBranches_ContinuesAfterFailure(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	// Create two commits and branches
	testutil.AddCommit("first", "file1")
	testParseArguments("new", "1")
	testutil.AddCommit("second", "file2")
	testParseArguments("new", "1")

	allCommits := templates.GetAllCommits()
	// allCommits[0] = "second" (newest), allCommits[1] = "first" (oldest)

	// Push current main to origin so branches diverge from origin/main
	// (branches were created from the old mergeBase, now origin/main is ahead)
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", gitutil.GetLocalMainBranchOrDie())

	// Mock both PRs as draft
	testExecutor.SetResponse("isDraft,true\nstate,OPEN\nnumber,2\nreviewRequestCount,0\nmergeStateStatus,BLOCKED",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)
	testExecutor.SetResponse("isDraft,true\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,BLOCKED",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	// Delete the "first" branch from origin so push fails (causing updateWithRebase to panic)
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", "--delete", allCommits[1].Branch)

	// Select all in the dialog
	interactive.SendToProgram(0,
		interactive.NewMessageKey(tea.KeySpace),
		interactive.NewMessageKey(tea.KeyDown),
		interactive.NewMessageKey(tea.KeySpace),
		interactive.NewMessageKey(tea.KeyEnter),
	)

	testParseArguments("sync-branches")

	// "second" branch (allCommits[0]) should still be updated despite "first" failing.
	// Verify that branch tip commit now matches the local commit.
	branchTip := strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rev-parse", allCommits[0].Branch))
	localCommit := allCommits[0].Commit
	assert.NotEqual(localCommit, branchTip, "branch should have been rebased to a new commit")

	// Verify we're back on main
	currentBranch := strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rev-parse", "--abbrev-ref", "HEAD"))
	assert.Equal(gitutil.GetLocalMainBranchOrDie(), currentBranch)
}

func TestSdSyncBranches_UncommittedChanges_StashesAndRestores(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	// Add "first" commit and create PR branch
	testutil.CommitFileChange("first", "file1", "original")
	testParseArguments("new", "1")

	// Amend the commit on main so its diff differs from the branch
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~1")
	testutil.CommitFileChange("first", "file1", "amended")

	// Create uncommitted changes (tracked and untracked)
	assert.NoError(os.WriteFile("file1", []byte("uncommitted-tracked"), 0644))
	assert.NoError(os.WriteFile("untracked-file", []byte("uncommitted-untracked"), 0644))

	// Mock PR status as draft
	testExecutor.SetResponse("isDraft,true\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,BLOCKED",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))

	testParseArguments("sync-branches")

	// Verify uncommitted tracked change was restored
	trackedContent, err := os.ReadFile("file1")
	assert.NoError(err)
	assert.Equal("uncommitted-tracked", string(trackedContent))

	// Verify untracked file was restored
	untrackedContent, err := os.ReadFile("untracked-file")
	assert.NoError(err)
	assert.Equal("uncommitted-untracked", string(untrackedContent))
}

func TestSdSyncBranches_WhenPRTargetsNonMainBase_UsesCorrectBase(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	mainBranch := gitutil.GetLocalMainBranchOrDie()

	// Create a base commit and push to establish origin/main.
	testutil.AddCommit("base", "base-file")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", mainBranch)

	// Create a "release" branch from the base commit and push it.
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "branch", "release", "HEAD")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", "release")

	// Add a commit on main that only exists on main (not on release).
	testutil.AddCommit("main-only", "main-only-file")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", mainBranch)

	// Add the feature commit and create a PR targeting release.
	testutil.CommitFileChange("feature", "feature-file", "original")
	testParseArguments("new", "--base", "release", "1")

	// Amend the commit on main so sync-branches has something to sync.
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~1")
	testutil.CommitFileChange("feature", "feature-file", "amended")

	allCommits := templates.GetAllCommits()

	// Mock gh pr view to return "release" as the base branch.
	testExecutor.SetResponse("release", nil, "gh", "pr", "view", allCommits[0].Branch, "--json", "baseRefName", util.MatchAnyRemainingArgs)

	// Mock PR status as draft so sync-branches uses rebase strategy.
	testExecutor.SetResponse("isDraft,true\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,BLOCKED",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	// Select the commit in the update dialog.
	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))

	testParseArguments("sync-branches")

	// Verify branch was updated with the amended content.
	branchFileContent := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", allCommits[0].Branch+":feature-file")
	assert.Equal("amended", branchFileContent)

	// Verify the branch is based on origin/release (not origin/main).
	// The branch should contain "base-file" (from release) but NOT "main-only-file".
	branchFiles := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "ls-tree", "--name-only", allCommits[0].Branch)
	assert.Contains(branchFiles, "base-file")
	assert.NotContains(branchFiles, "main-only-file")
}

func TestSdSyncBranches_WhenPRTargetsNonMainBase_ResetsToLocalBaseBranch(t *testing.T) {
	assert := assert.New(t)
	testExecutor := testutil.InitTest(t, slog.LevelError)

	mainBranch := gitutil.GetLocalMainBranchOrDie()

	testutil.AddCommit("base", "base-file")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", mainBranch)
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "branch", "release", "HEAD")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", "release")

	testutil.AddCommit("main-only", "main-only-file")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", mainBranch)

	testutil.CommitFileChange("feature", "feature-file", "original")
	testParseArguments("new", "--base", "release", "1")

	// Add a commit that exists only on the local release branch.
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "switch", "release")
	testutil.AddCommit("release-only", "release-only-file")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "switch", mainBranch)

	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~1")
	testutil.CommitFileChange("feature", "feature-file", "amended")

	allCommits := templates.GetAllCommits()
	testExecutor.SetResponse("release", nil, "gh", "pr", "view", allCommits[0].Branch, "--json", "baseRefName", util.MatchAnyRemainingArgs)
	testExecutor.SetResponse("isDraft,true\nstate,OPEN\nnumber,1\nreviewRequestCount,0\nmergeStateStatus,BLOCKED",
		nil, "gh", "api", "graphql", util.MatchAnyRemainingArgs)

	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))
	testParseArguments("sync-branches")

	branchFiles := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "ls-tree", "--name-only", allCommits[0].Branch)
	assert.Contains(branchFiles, "base-file")
	assert.Contains(branchFiles, "release-only-file")
	assert.NotContains(branchFiles, "main-only-file")
	assert.Equal("amended", util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", allCommits[0].Branch+":feature-file"))
}

// Creates branches "first" and "second" (second does not contain first), puts them in a gh stack, and
// amends "second" on main so that only "second" is out of sync. Returns the commits, newest first.
func setupOutOfSyncStack(t *testing.T) []templates.GitLog {
	testutil.CommitFileChange("first", "file1", "first-content")
	testParseArguments("new", "1")
	testutil.CommitFileChange("second", "file2", "second-content")
	testParseArguments("new", "1")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--soft", "HEAD~1")
	testutil.CommitFileChange("second", "file2", "amended")
	allCommits := templates.GetAllCommits()
	writeGhStackFile(t, allCommits[1].Branch, allCommits[0].Branch)
	return allCommits
}

func TestSdSyncBranches_Stack_SelectingOneBranchRebuildsWholeStack(t *testing.T) {
	assert := assert.New(t)
	_ = testutil.InitTest(t, slog.LevelError)
	allCommits := setupOutOfSyncStack(t)

	// Enter on the newest row selects its whole stack.
	interactive.SendToProgram(0, interactive.NewMessageKey(tea.KeyEnter))

	out := testParseArguments("--log-level", "info", "sync-branches")

	secondBranch := allCommits[0].Branch
	firstBranch := allCommits[1].Branch
	assert.Equal("amended", util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", secondBranch+":file2"))
	assert.Equal("first-content", util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", secondBranch+":file1"),
		"second should be stacked on first")
	_, err := util.Execute(util.ExecuteOptions{}, "git", "merge-base", "--is-ancestor", firstBranch, secondBranch)
	assert.NoError(err, "first should be an ancestor of second")
	assert.Equal(gitutil.GetLocalMainBranchOrDie(), strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rev-parse", "--abbrev-ref", "HEAD")))
	assert.Contains(out, "sd checkout 1 && gh stack push && git checkout "+gitutil.GetLocalMainBranchOrDie())
}

func TestSdSyncBranches_Stack_UnselectingOneBranchUnselectsWholeStack(t *testing.T) {
	assert := assert.New(t)
	_ = testutil.InitTest(t, slog.LevelError)
	allCommits := setupOutOfSyncStack(t)
	tipBefore := util.ExecuteOrDieTrimmed(util.ExecuteOptions{}, "git", "rev-parse", allCommits[0].Branch)

	// Cancelling exits via appConfig.Exit, which the test harness turns into a panic.
	defer func() {
		_ = recover()
		assert.Equal(tipBefore, util.ExecuteOrDieTrimmed(util.ExecuteOptions{}, "git", "rev-parse", allCommits[0].Branch))
	}()

	// Select (selects both rows), unselect on the other row (unselects both), cancel.
	interactive.SendToProgram(0,
		interactive.NewMessageKey(tea.KeySpace),
		interactive.NewMessageKey(tea.KeyDown),
		interactive.NewMessageKey(tea.KeySpace),
		interactive.NewMessageKey(tea.KeyEsc),
	)

	testParseArguments("sync-branches")
}

func TestSdSyncBranches_Stack_CommandLineIndicatorIncludesWholeStack(t *testing.T) {
	assert := assert.New(t)
	_ = testutil.InitTest(t, slog.LevelError)
	allCommits := setupOutOfSyncStack(t)

	// list index 2 is the "first" commit, the lower branch of the stack
	out := testParseArguments("--log-level", "info", "sync-branches", "2")

	assert.Contains(out, "Including "+allCommits[0].Branch)
	assert.Equal("first-content", util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", allCommits[0].Branch+":file1"))
	assert.Equal("amended", util.ExecuteOrDie(util.ExecuteOptions{}, "git", "show", allCommits[0].Branch+":file2"))
}

func TestSdSyncBranches_Stack_BranchWithoutCommit_PanicsAndChangesNothing(t *testing.T) {
	assert := assert.New(t)
	_ = testutil.InitTest(t, slog.LevelError)
	allCommits := setupOutOfSyncStack(t)
	writeGhStackFile(t, allCommits[1].Branch, "missing-branch", allCommits[0].Branch)
	tipBefore := util.ExecuteOrDieTrimmed(util.ExecuteOptions{}, "git", "rev-parse", allCommits[0].Branch)

	out := new(bytes.Buffer)
	defer func() {
		assert.NotNil(recover(), "expected exit for stack branch without a commit")
		assert.Contains(out.String(), "missing-branch")
		assert.Equal(tipBefore, util.ExecuteOrDieTrimmed(util.ExecuteOptions{}, "git", "rev-parse", allCommits[0].Branch))
	}()

	testParseArgumentsWithOut(out, "sync-branches", "1")
	assert.Fail("did not exit for stack branch without a commit")
}

func TestSdSyncBranches_Stack_CherryPickConflict_RestoresWholeStack(t *testing.T) {
	assert := assert.New(t)
	_ = testutil.InitTest(t, slog.LevelError)

	testutil.CommitFileChange("setup", "file1", "base")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", gitutil.GetLocalMainBranchOrDie())
	testutil.CommitFileChange("first", "file2", "f")
	testParseArguments("new", "1")
	testutil.CommitFileChange("second", "file1", "s1")
	testParseArguments("new", "1")
	// origin/main moves on with a change that conflicts with what "second" changes on top of "pre".
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "reset", "--hard", "HEAD~2")
	testutil.CommitFileChange("conflicting", "file1", "conflict")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "push", "origin", gitutil.GetLocalMainBranchOrDie())
	testutil.CommitFileChange("pre", "file1", "pre")
	testutil.CommitFileChange("first", "file2", "f")
	testutil.CommitFileChange("second", "file1", "s2")
	allCommits := templates.GetAllCommits()
	writeGhStackFile(t, allCommits[1].Branch, allCommits[0].Branch)
	firstTipBefore := util.ExecuteOrDieTrimmed(util.ExecuteOptions{}, "git", "rev-parse", allCommits[1].Branch)
	secondTipBefore := util.ExecuteOrDieTrimmed(util.ExecuteOptions{}, "git", "rev-parse", allCommits[0].Branch)

	testParseArguments("sync-branches", "1")

	assert.Equal(firstTipBefore, util.ExecuteOrDieTrimmed(util.ExecuteOptions{}, "git", "rev-parse", allCommits[1].Branch))
	assert.Equal(secondTipBefore, util.ExecuteOrDieTrimmed(util.ExecuteOptions{}, "git", "rev-parse", allCommits[0].Branch))
	assert.Equal(gitutil.GetLocalMainBranchOrDie(), strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "rev-parse", "--abbrev-ref", "HEAD")))
}
