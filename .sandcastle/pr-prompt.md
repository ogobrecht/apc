# Publish the pull request for #{{TASK_ID}} — {{ISSUE_TITLE}}

Read the ticket with `gh issue view {{TASK_ID}}`. Review the commits and diff between `{{TARGET_BRANCH}}` and `{{BRANCH}}`, including any changes made during review. Use the ticket and the actual diff to write a concise, descriptive title and a Markdown body for the maintainer.

Run the relevant checks on the reviewed commits to gather evidence. Keep the reviewed commits and worktree intact.

Start the body with `Closes #{{TASK_ID}}`, then use these sections.

- **Summary** — explain what changed, why it mattered, and what the maintainer will see. Include a small diagram, tree, or diff sketch when it clarifies the change.
- **Evidence** — show before-and-after behavior when you can verify it. List the checks you ran and their results. Call out any relevant checks you could not run. Use actual results.
- **Release impact** — classify the change using the [CLI versioning policy](https://github.com/ogobrecht/apc/blob/main/docs/versioning.md). State the proposed bump and call out any compatibility breaks, including what users need to change.
- **Merge Danger** — briefly say how easy the change is to reverse and what it affects.

Check for an existing open pull request from `{{BRANCH}}` in this repository. If one exists, report its URL.

Otherwise, write the body to a temporary file outside the worktree and push only the reviewed ticket branch. If HTTPS Git needs credentials, use the GitHub CLI credential helper for that command.

```sh
git -c credential.helper= -c 'credential.helper=!gh auth git-credential' push origin 'refs/heads/{{BRANCH}}:refs/heads/{{BRANCH}}'
gh pr create --base '{{TARGET_BRANCH}}' --head '{{BRANCH}}' --title "$title" --body-file "$body_file"
```

Leave the pull request open for the maintainer to review. Keep the issue open and leave the base branch untouched. Report the GitHub pull request URL after creation succeeds.
