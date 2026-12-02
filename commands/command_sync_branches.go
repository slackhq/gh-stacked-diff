package commands

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/slackhq/gh-stacked-diff/v2/gitutil"
	"github.com/slackhq/gh-stacked-diff/v2/interactive"
	"github.com/slackhq/gh-stacked-diff/v2/templates"
	"github.com/slackhq/gh-stacked-diff/v2/util"
	"github.com/spf13/cobra"
)

func createSyncBranchesCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sync-branches [commitIndicator [commitIndicator...]]",
		Short: "Sync PR branches with contents of the local " + gitutil.GetMainBranchForHelp() + " commit",
		Long: "Sync PR branches so they match the contents of local " + gitutil.GetMainBranchForHelp() + ".\n" +
			"\n" +
			"This is the opposite of `replace-commit`. It updates PR branches to the contents of the corresponding \n" +
			"commits on local main and pushes to remote. Use this after `sd rebase-main` to update your PR \n" +
			"branches. Uses `git rebase` if the PR is in draft status, or `git merge` if the PR is open.\n" +
			"\n" +
			"Pass one or more commit indicators to sync those PR branches non-interactively.\n" +
			"Otherwise, shows a selection dialog with PR branches whose diffs differ from the\n" +
			"commit on local " + gitutil.GetMainBranchForHelp() + ". Branches already in sync are not selectable.\n" +
			"\n" +
			"Branches in a `gh stack` stack are synced all or nothing: selecting one selects the whole stack, and\n" +
			"every branch in the stack must have a commit ahead of origin/" + gitutil.GetMainBranchForHelp() + ". The stack is rebuilt\n" +
			"locally, bottom first, by resetting each branch and cherry-picking its commit on top of the previous\n" +
			"branch. Nothing is pushed; use `sd checkout <top-commit> && gh stack push` afterwards.\n" +
			"\n" +
			"Draft PRs: Branch is recreated from origin/" + gitutil.GetMainBranchForHelp() + " with the commit\n" +
			"cherry-picked on top, then force-pushed.\n" +
			"\n" +
			"Non-draft PRs: origin/" + gitutil.GetMainBranchForHelp() + " is merged into the branch, creating\n" +
			"a merge commit, then pushed.",
		Args: cobra.ArbitraryArgs,
		Annotations: map[string]string{
			checkRepoAnnotation: "true",
		},
	}
	indicatorTypeString := addIndicatorFlag(cmd)
	cmd.Run = func(cmd *cobra.Command, args []string) {
		syncBranches(args, indicatorTypeString)
	}
	return cmd
}

type branchUpdateType int

const (
	branchUpToDate branchUpdateType = iota
	branchNeedsPushOnly
	branchNeedsContentUpdate
)

func syncBranches(args []string, indicatorTypeString *string) {
	gitutil.RequireMainBranch()
	shouldPopStash := gitutil.Stash("sync-branches")
	defer gitutil.PopStash(shouldPopStash)
	newCommits := templates.GetNewCommits("HEAD", "")
	if len(newCommits) == 0 {
		slog.Info("No commits ahead of origin/" + gitutil.GetRemoteMainBranchOrDie())
		return
	}
	branchNames := make([]string, len(newCommits))
	for i, log := range newCommits {
		branchNames[i] = log.Branch
	}
	prBranches := gitutil.CheckLocalBranches("", branchNames)

	mainBranch := gitutil.GetLocalMainBranchOrDie()
	disabledBranches := make(map[string]bool)
	updateTypes := make(map[string]branchUpdateType)
	stacksByBranch := make(map[string][]string)
	outOfSyncStacks := make(map[string]bool)
	for i := range newCommits {
		commit := &newCommits[i]
		if !slices.Contains(prBranches, commit.Branch) {
			continue
		}
		stack := gitutil.GetGhStackBranches(commit.Branch)
		stackKey := strings.Join(stack, "\n")
		if len(stack) > 0 {
			stacksByBranch[commit.Branch] = stack
			if outOfSyncStacks[stackKey] {
				// Stacks are synced all or nothing, so there is no need to check the rest of the stack.
				continue
			}
		}
		updateType := getBranchUpdateType(commit, mainBranch)
		updateTypes[commit.Branch] = updateType
		if updateType == branchUpToDate {
			disabledBranches[commit.Branch] = true
		} else if len(stack) > 0 {
			outOfSyncStacks[stackKey] = true
		}
	}
	enableOutOfSyncStacks(disabledBranches, stacksByBranch)
	hasEnabledBranch := false
	for _, commit := range newCommits {
		if slices.Contains(prBranches, commit.Branch) && !disabledBranches[commit.Branch] {
			hasEnabledBranch = true
		}
	}
	if len(args) == 0 && !hasEnabledBranch {
		slog.Info("All PR branches are already in sync")
		return
	}
	targetCommits := getTargetCommits(args, indicatorTypeString, interactive.CommitSelectionOptions{
		CommitType:       interactive.CommitTypePr,
		MultiSelect:      true,
		Prompt:           "Select PR branches to update with " + mainBranch + ":",
		DisabledBranches: disabledBranches,
		GroupStacks:      true,
	})
	selectedCommits := filterSyncableCommits(targetCommits, prBranches, disabledBranches)
	if len(selectedCommits) == 0 {
		slog.Info("All selected PR branches are already in sync")
		return
	}
	selectedCommits = includeWholeStacks(selectedCommits, newCommits, prBranches, stacksByBranch)
	stacks, plainCommits := splitStacks(selectedCommits, stacksByBranch)
	requireCommitForEveryStackBranch(stacks, selectedCommits)
	for _, stack := range stacks {
		stackCommits := make([]templates.GitLog, len(stack))
		for i, branch := range stack {
			stackCommits[i] = selectedCommits[slices.IndexFunc(selectedCommits, func(commit templates.GitLog) bool { return commit.Branch == branch })]
		}
		if rebuildStack(stackCommits, mainBranch) {
			topIndex := slices.IndexFunc(newCommits, func(commit templates.GitLog) bool { return commit.Branch == stack[len(stack)-1] }) + 1
			slog.Info(fmt.Sprint("Stack ", strings.Join(stack, ", "), " was rebuilt locally. To push it run: ",
				"sd checkout ", topIndex, " && gh stack push && git checkout ", mainBranch))
		}
	}
	for _, commit := range plainCommits {
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Warn(fmt.Sprint("Failed to update branch ", commit.Branch, ": ", r))
					gitutil.GitSwitch(mainBranch)
				}
			}()
			if updateTypes[commit.Branch] == branchNeedsPushOnly {
				slog.Info(fmt.Sprint("Branch ", commit.Branch, " is up to date locally but remote branch needs to be pushed"))
				pushPrBranch(commit)
			} else {
				updatePrBranch(commit, mainBranch)
			}
		}()
	}
}

// enableOutOfSyncStacks makes the branches of a `gh stack` stack be enabled or disabled together:
// a stack is disabled only if all of its branches that have a commit are in sync.
func enableOutOfSyncStacks(disabledBranches map[string]bool, stacksByBranch map[string][]string) {
	for _, stack := range stacksByBranch {
		allInSync := true
		for _, branch := range stack {
			if _, hasCommit := stacksByBranch[branch]; hasCommit && !disabledBranches[branch] {
				allInSync = false
			}
		}
		if !allInSync {
			for _, branch := range stack {
				delete(disabledBranches, branch)
			}
		}
	}
}

// includeWholeStacks adds to selected the commits of the other branches of any stack that it has a branch of,
// because stacks are synced all or nothing.
func includeWholeStacks(selected []templates.GitLog, newCommits []templates.GitLog, prBranches []string, stacksByBranch map[string][]string) []templates.GitLog {
	result := slices.Clone(selected)
	for _, commit := range selected {
		for _, branch := range stacksByBranch[commit.Branch] {
			if slices.ContainsFunc(result, func(c templates.GitLog) bool { return c.Branch == branch }) {
				continue
			}
			index := slices.IndexFunc(newCommits, func(c templates.GitLog) bool { return c.Branch == branch })
			if index == -1 || !slices.Contains(prBranches, branch) {
				continue
			}
			slog.Info(fmt.Sprint("Including ", branch, " because it is in the same gh stack as ", commit.Branch))
			result = append(result, newCommits[index])
		}
	}
	return result
}

// splitStacks returns the stacks (branches in `gh stack` order, bottom first) that selected has branches of,
// and the selected commits that are not in a stack.
func splitStacks(selected []templates.GitLog, stacksByBranch map[string][]string) ([][]string, []templates.GitLog) {
	stacks := [][]string{}
	plainCommits := []templates.GitLog{}
	for _, commit := range selected {
		stack := stacksByBranch[commit.Branch]
		if len(stack) == 0 {
			plainCommits = append(plainCommits, commit)
		} else if !slices.ContainsFunc(stacks, func(s []string) bool { return slices.Equal(s, stack) }) {
			stacks = append(stacks, stack)
		}
	}
	return stacks, plainCommits
}

// requireCommitForEveryStackBranch panics, before anything is changed, if a branch of any of the stacks has no commit in selected.
func requireCommitForEveryStackBranch(stacks [][]string, selected []templates.GitLog) {
	missing := []string{}
	for _, stack := range stacks {
		for _, branch := range stack {
			if !slices.ContainsFunc(selected, func(c templates.GitLog) bool { return c.Branch == branch }) {
				missing = append(missing, branch)
			}
		}
	}
	if len(missing) > 0 {
		panic(fmt.Sprint("Cannot sync a gh stack unless every branch in it has a commit that is ahead of origin/",
			gitutil.GetRemoteMainBranchOrDie(), ". No commit for: ", strings.Join(missing, ", ")))
	}
}

// rebuildStack recreates each branch of a `gh stack` stack locally, bottom first, as the commit cherry-picked on top of
// the previous branch (the first is based on the merge-base with the remote main branch). Nothing is pushed.
// commits are in stack order. If anything fails all of the branches are restored and false is returned.
func rebuildStack(commits []templates.GitLog, mainBranch string) (success bool) {
	appConfig := util.GetAppConfig()
	rollbackManager := &gitutil.GitRollbackManager{}
	defer func() {
		if r := recover(); r != nil {
			rollbackManager.Restore(r)
			gitutil.GitSwitch(mainBranch)
			slog.Warn(fmt.Sprint("Failed to rebuild stack, restored original branches: ", r))
			success = false
		}
	}()
	for _, commit := range commits {
		gitutil.GitSwitch(commit.Branch)
		rollbackManager.SaveState()
	}
	base := gitutil.GetSyncStartPoint(gitutil.GetRemoteMainBranchOrDie(), mainBranch)
	for _, commit := range commits {
		slog.Info(fmt.Sprint("Rebuilding stacked branch: ", commit.Branch))
		gitutil.GitSwitch(commit.Branch)
		util.ExecuteOrDie(util.ExecuteOptions{Io: appConfig.Io}, "git", "reset", "--hard", base)
		gitutil.CherryPickOrDie(util.ExecuteOptions{Io: appConfig.Io}, "", commit.Commit)
		base = commit.Branch
	}
	gitutil.GitSwitch(mainBranch)
	return true
}

// filterSyncableCommits validates and filters commits selected for syncing.
// Commits without a PR branch cause a panic; commits already in sync (in
// disabledBranches) are skipped with a log message. Commits chosen via the
// interactive dialog already satisfy both conditions, so this only has an effect
// for commits resolved from command-line indicators.
func filterSyncableCommits(commits []templates.GitLog, prBranches []string, disabledBranches map[string]bool) []templates.GitLog {
	syncable := make([]templates.GitLog, 0, len(commits))
	for _, commit := range commits {
		if !slices.Contains(prBranches, commit.Branch) {
			panic(fmt.Sprint("Commit ", commit.Commit, " (", commit.Subject, ") has no PR branch to sync"))
		}
		if disabledBranches[commit.Branch] {
			slog.Info(fmt.Sprint("Branch ", commit.Branch, " is already in sync, skipping"))
			continue
		}
		syncable = append(syncable, commit)
	}
	return syncable
}

func getBranchUpdateType(commit *templates.GitLog, mainBranch string) branchUpdateType {
	commitDiff := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "diff", "--binary", commit.Commit+"~1", commit.Commit)
	mergeBase := gitutil.GetMergeBase(gitutil.GetBaseBranchForPr(commit.Branch), commit.Branch)
	branchDiff := util.ExecuteOrDie(util.ExecuteOptions{}, "git", "diff", "--binary", mergeBase, commit.Branch)
	if commitDiff != branchDiff {
		return branchNeedsContentUpdate
	}
	startPoint := gitutil.GetSyncStartPoint(gitutil.GetBaseBranchForPr(commit.Branch), mainBranch)
	if !gitutil.IsAncestor(startPoint, commit.Branch) {
		return branchNeedsContentUpdate
	}
	if remoteBranchDiffersFromLocal(commit.Branch) {
		return branchNeedsPushOnly
	}
	return branchUpToDate
}

func remoteBranchDiffersFromLocal(branch string) bool {
	if !gitutil.RemoteHasBranch(branch) {
		return false
	}
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "fetch", "origin", branch)
	localTip := util.ExecuteOrDieTrimmed(util.ExecuteOptions{}, "git", "rev-parse", branch)
	remoteTip := util.ExecuteOrDieTrimmed(util.ExecuteOptions{}, "git", "rev-parse", "origin/"+branch)
	return localTip != remoteTip
}

func pushPrBranch(commit templates.GitLog) {
	if _, err := gitutil.GitPush(util.ExecuteOptions{}, "push", "origin", commit.Branch+":"+commit.Branch); err != nil {
		slog.Info("Regular push failed, force pushing instead.")
		gitutil.GitPushOrDie(util.ExecuteOptions{}, "push", "--force-with-lease", "origin", commit.Branch+":"+commit.Branch)
	}
}

func updatePrBranch(commit templates.GitLog, mainBranch string) {
	appConfig := util.GetAppConfig()
	prStatus := gitutil.GetPullRequestStatus(commit.Branch, 0)
	if prStatus.IsDraft {
		updateWithRebase(commit, mainBranch, appConfig)
	} else {
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Warn(fmt.Sprint("Merge failed for ", commit.Branch, ": ", r, ". Falling back to rebase."))
					// nolint:errcheck
					util.Execute(util.ExecuteOptions{}, "git", "merge", "--abort")
					// nolint:errcheck
					util.Execute(util.ExecuteOptions{}, "git", "reset", "--hard")
					gitutil.GitSwitch(mainBranch)
					updateWithRebase(commit, mainBranch, appConfig)
				}
			}()
			updateWithMerge(commit, mainBranch, appConfig)
		}()
	}
}

func updateWithRebase(commit templates.GitLog, mainBranch string, appConfig util.AppConfig) {
	branch := commit.Branch
	slog.Info(fmt.Sprint("Updating draft PR branch: ", branch))
	startPoint := gitutil.GetSyncStartPoint(gitutil.GetBaseBranchForPr(commit.Branch), mainBranch)
	util.ExecuteOrDie(util.ExecuteOptions{Io: appConfig.Io}, "git", "branch", "-f", branch, startPoint)
	gitutil.GitSwitch(branch)
	gitutil.CherryPickOrDie(util.ExecuteOptions{Io: appConfig.Io}, "", commit.Commit)
	gitutil.GitPushOrDie(util.ExecuteOptions{}, "push", "--force-with-lease", "origin", branch+":"+branch)
	gitutil.GitSwitch(mainBranch)
	slog.Info(fmt.Sprint("Updated draft PR branch: ", branch))
}

func updateWithMerge(commit templates.GitLog, mainBranch string, appConfig util.AppConfig) {
	branch := commit.Branch
	slog.Info(fmt.Sprint("Updating PR branch: ", branch))
	startPoint := gitutil.GetSyncStartPoint(gitutil.GetBaseBranchForPr(commit.Branch), mainBranch)
	gitutil.GitSwitch(branch)
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "fetch", "origin", branch)
	util.ExecuteOrDie(util.ExecuteOptions{Io: appConfig.Io}, "git", "merge", "origin/"+branch)
	if _, err := util.Execute(util.ExecuteOptions{Io: appConfig.Io}, "git", "merge", startPoint); err != nil {
		resolveMergeConflict(commit, appConfig)
	}
	applyCommitDiff(commit, appConfig)
	util.ExecuteOrDie(util.ExecuteOptions{Io: appConfig.Io}, "git", "commit", "-m", "Apply commit diff")
	gitutil.GitPushOrDie(util.ExecuteOptions{}, "push", "origin", branch+":"+branch)
	gitutil.GitSwitch(mainBranch)
	slog.Info(fmt.Sprint("Updated PR branch: ", branch))
}

func resolveMergeConflict(commit templates.GitLog, appConfig util.AppConfig) {
	defer func() {
		if r := recover(); r != nil {
			// nolint:errcheck
			util.Execute(util.ExecuteOptions{}, "git", "merge", "--abort")
			panic(r)
		}
	}()
	commitDiffFiles := strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "diff", "--name-only", commit.Commit+"~1", commit.Commit))
	commitDiffFileSet := make(map[string]bool)
	if commitDiffFiles != "" {
		for _, f := range strings.Split(commitDiffFiles, "\n") {
			commitDiffFileSet[f] = true
		}
	}
	conflictedFiles := strings.TrimSpace(util.ExecuteOrDie(util.ExecuteOptions{}, "git", "diff", "--name-only", "--diff-filter=U"))
	if conflictedFiles != "" {
		for _, f := range strings.Split(conflictedFiles, "\n") {
			if !commitDiffFileSet[f] {
				panic(fmt.Sprint("Merge conflict in a file that is not part of commit diff: ", f))
			}
		}
	}
	// Resolve the conflict by taking the start point version; the content is transient
	// because applyCommitDiff overwrites these files with the commit's version next.
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "checkout", "--theirs", ".")
	util.ExecuteOrDie(util.ExecuteOptions{}, "git", "add", ".")
	// GIT_EDITOR=true prevents merge --continue from opening an editor for the
	// merge commit message, which fails on CI where no editor is configured.
	continueOptions := util.ExecuteOptions{Io: appConfig.Io, EnvironmentVariables: []string{"GIT_EDITOR=true"}}
	util.ExecuteOrDie(continueOptions, "git", "merge", "--continue")
}

func applyCommitDiff(commit templates.GitLog, appConfig util.AppConfig) {
	util.ExecuteOrDie(util.ExecuteOptions{Io: appConfig.Io}, "git", "cherry-pick", "--no-commit", "--strategy-option=theirs", commit.Commit)
}
