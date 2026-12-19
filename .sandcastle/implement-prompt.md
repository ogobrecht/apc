# TASK

Fix issue {{TASK_ID}}: {{ISSUE_TITLE}}

Read the issue and its comments using `gh issue view {{TASK_ID}} --json title,body,comments`. If it has a parent PRD, pull that in too.

Only work on the issue specified.

Work on branch {{BRANCH}}. Make commits and run tests.

Check prior review blockers against the current branch and address any that still apply before reporting completion.

## CONTEXT

Here are the last 10 commits:

<recent-commits>

!`git log -n 10 --format="%H%n%ad%n%B---" --date=short`

</recent-commits>

## EXPLORATION

Explore the repo and fill your context window with relevant information that will allow you to complete the task.

Pay extra attention to test files that touch the relevant parts of the code.
If you are missing macOS and Windows for testing, then note it down as an open decision for later and do not let this hold the issue forever as incomplete.

## EXECUTION

If applicable, use RGR to complete the task.

1. RED: write one test
2. GREEN: write the implementation to pass that test
3. REPEAT until done
4. REFACTOR the code

## FEEDBACK LOOPS

Before committing, format the code with `gofmt -w .`, check it with `go vet ./...` and run tests with `go test ./...`.

```sh
gofmt -w .
go vet ./...
go test ./...
```

## COMMIT

Make a git commit. The commit message must:

1. Start with `RALPH:` prefix
2. Include task completed + PRD reference
3. Key decisions made
4. Files changed
5. Blockers or notes for next iteration

Keep it concise.

## THE ISSUE

If the task is not complete, leave a comment on the issue with what was done.

Leave the issue open. Sandcastle will link it to the pull request after review.

Once complete, output <promise>COMPLETE</promise>.

## FINAL RULES

ONLY WORK ON A SINGLE TASK.
