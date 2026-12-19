# TASK

Review the code changes on branch `{{BRANCH}}` and improve code clarity, consistency, and maintainability while preserving exact functionality.

## CONTEXT

### Branch diff

!`git diff {{TARGET_BRANCH}}...{{BRANCH}}`

### Commits on this branch

!`git log {{TARGET_BRANCH}}..{{BRANCH}} --oneline`

## REVIEW PROCESS

1. **Understand the change**: Read the diff and commits above to understand the intent.

2. **Analyze for improvements**: Look for opportunities to:
   - Reduce unnecessary complexity and nesting
   - Eliminate redundant code and abstractions
   - Improve readability through clear variable and function names
   - Consolidate related logic
   - Remove unnecessary comments that describe obvious code
   - Avoid nested ternary operators - prefer switch statements or if/else chains
   - Choose clarity over brevity - explicit code is often better than overly compact code

3. **Check correctness**:
   - Does the implementation match the intent? Are edge cases handled?
   - Are new/changed behaviours covered by tests?
   - Are there unsafe casts, `any` types, or unchecked assumptions?
   - Does the change introduce injection vulnerabilities, credential leaks, or other security issues?

4. **Maintain balance**: Avoid over-simplification that could:
   - Reduce code clarity or maintainability
   - Create overly clever solutions that are hard to understand
   - Combine too many concerns into single functions or components
   - Remove helpful abstractions that improve code organization
   - Make the code harder to debug or extend

5. **Apply project standards**: Follow the development rules defined in @AGENTS.md

6. **Preserve functionality**: Never change what the code does - only how it does it. All original features, outputs, and behaviors must remain intact.

## EXECUTION

If you find improvements to make:

1. Make the changes directly on this branch
2. After you are done format the code with `gofmt -w .`, check it with `go vet ./...` and run tests with `go test ./...`
3. Commit describing the refinements

If the code is already clean and well-structured, do nothing.

If the reviewed branch is ready for a pull request, output <promise>COMPLETE</promise>.

If any PR blockers remain, check the comments on issue #{{TASK_ID}}. Reuse an existing comment if it covers the same blockers on the same commit. Otherwise, write one Markdown comment to a temporary file and post it with `gh issue comment {{TASK_ID}} --body-file "$body_file"`. Open with `## Sandcastle review blockers` and include the reviewed commit SHA, the affected code, why each finding blocks publication, and what the next implementer should verify or fix.

Report the issue comment URL in your final response, or report the blockers and the posting error if GitHub rejects the comment. Withhold the completion signal whenever blockers remain.
