# ISSUES

Here are the open issues in the repo:

<issues-json>

!`gh issue list --state open --label ready-for-agent --limit 100 --json number,title,body,labels,comments,blockedBy --jq '[.[] | {number, title, body, labels: [.labels[].name], comments: [.comments[].body], blockedBy: [.blockedBy.nodes[]? | select(.state == "OPEN") | .number]}]'`

</issues-json>

The list above has already been filtered to issues ready for work.

These open pull requests come from ticket branches in this repo:

<open-prs-json>

!`gh pr list --state open --limit 1000 --json headRefName,isCrossRepository --jq '[.[] | select((.isCrossRepository | not) and (.headRefName | startswith("sandcastle/issue-"))) | .headRefName]'`

</open-prs-json>

## TASK

Analyze the open issues and build a dependency graph. For each issue, determine whether it **blocks** or **is blocked by** any other open issue.

An issue B is **blocked by** issue A if:

- GitHub lists A as an open blocker of B
- B requires code or infrastructure that A introduces
- B and A modify overlapping files or modules, making concurrent work likely to produce merge conflicts
- B's requirements depend on a decision or API shape that A will establish

An issue is **unblocked** if it has zero blocking dependencies on other open issues.

Skip issues that already have an open pull request from `sandcastle/issue-{id}`. An issue with an open PR can still block another issue until its work has merged. For tickets whose only conflict is working on overlapping files at the same time, select one ticket to work on first.

## OUTPUT

Output your plan as a JSON object wrapped in `<plan>` tags:

<plan>
{"issues": [{"id": "42", "title": "Fix auth bug"}]}
</plan>

Include only runnable issues. If none are available, output `<plan>{"issues": []}</plan>` so the run can exit cleanly.
