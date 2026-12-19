import { execFileSync } from "node:child_process";
import * as sandcastle from "@ai-hero/sandcastle";
import { podman } from "@ai-hero/sandcastle/sandboxes/podman";
import { z } from "zod";

// The planner emits its plan as JSON inside <plan> tags; Output.object extracts
// and validates it against this schema. We use Zod here, but any Standard
// Schema validator works just as well — Valibot, ArkType, etc. See
// https://standardschema.dev.
const planSchema = z.object({
    issues: z.array(
        z.object({ id: z.string().regex(/^[1-9][0-9]*$/), title: z.string() })
    )
});

const branchForIssue = (id: string) => `sandcastle/issue-${id}`;

const isAheadOfHead = (branch: string): boolean => {
    const count = execFileSync("git", ["rev-list", "--count", `HEAD..${branch}`], {
        encoding: "utf8",
        timeout: 10_000
    });
    return Number(count.trim()) > 0;
};

const findOpenPullRequest = async (sandbox: sandcastle.Sandbox): Promise<string> => {
    const result = await sandbox.exec(
        `timeout 30s gh pr list --state open --head '${sandbox.branch}' --json url,isCrossRepository --jq 'map(select(.isCrossRepository | not)) | .[0].url // empty'`
    );
    if (result.exitCode !== 0) {
        throw new Error(`Checking for an open pull request failed (exit ${result.exitCode})`);
    }
    return result.stdout.trim();
};

// Maximum number of plan, implement, review, and publish cycles.
const MAX_ITERATIONS = 10;

// Install dependencies only in ticket worktrees. The planner bind-mounts
// the host checkout, so installing there would modify the host node_modules.
const installHooks = {
    sandbox: { onSandboxReady: [{ command: "npm install" }] }
};

// Copy node_modules from the host into the worktree before each execute
// sandbox starts. Avoids a full npm install from scratch; the hook above
// handles platform-specific binaries and any packages added since the last
// copy. Safe only with a worktree — never pair this with a head bind-mount.
const copyToWorktree = ["node_modules"];

// ---------------------------------------------------------------------------
// Main loop
// ---------------------------------------------------------------------------

for (let iteration = 1; iteration <= MAX_ITERATIONS; iteration++) {
    console.log(`\n=== Iteration ${iteration}/${MAX_ITERATIONS} ===\n`);

    // -------------------------------------------------------------------------
    // Phase 1: Plan
    //
    // The planning agent reads the open issue list,
    // builds a dependency graph, and selects the issues that can be worked in
    // parallel right now (i.e., no blocking dependencies on other open issues).
    //
    // It outputs a <plan> JSON block — Output.object parses and validates it.
    // -------------------------------------------------------------------------
    const plan = await sandcastle.run({
        sandbox: podman({
            mounts: [
                {
                    hostPath: "~/.codex/auth.json",
                    sandboxPath: "/home/agent/.codex/auth.json",
                    readonly: false
                }
            ]
        }),
        name: "planner",
        // One iteration is enough: the planner just needs to read and reason,
        // not write code. (Structured output requires maxIterations: 1.)
        maxIterations: 1,
        // For planning: dependency analysis benefits from deeper reasoning.
        agent: sandcastle.codex("gpt-6.2-sol", { effort: "high" }),
        promptFile: "./.sandcastle/plan-prompt.md",
        // Extract and validate the <plan> JSON into a typed object. Throws
        // StructuredOutputError if the tag is missing, the JSON is malformed, or
        // validation fails — which aborts the loop.
        output: sandcastle.Output.object({ tag: "plan", schema: planSchema })
    });

    const issues = [...new Map(plan.output.issues.map((issue) => [issue.id, issue])).values()]
        .map((issue) => ({ ...issue, branch: branchForIssue(issue.id) }));

    if (issues.length === 0) {
        // No unblocked work — either everything is done or everything is blocked.
        console.log("No unblocked issues to work on. Exiting.");
        break;
    }

    console.log(
        `Planning complete. ${issues.length} issue(s) to work in parallel:`
    );
    for (const issue of issues) {
        console.log(`  ${issue.id}: ${issue.title} → ${issue.branch}`);
    }

    // Each ticket is implemented, reviewed, and published in its own worktree.
    // A failed ticket leaves the other pipelines running.
    const settled = await Promise.allSettled(
        issues.map(async (issue) => {
            const sandbox = await sandcastle.createSandbox({
                branch: issue.branch,
                sandbox: podman({
                    mounts: [
                        {
                            hostPath: "~/.codex/auth.json",
                            sandboxPath: "/home/agent/.codex/auth.json",
                            readonly: false
                        }
                    ]
                }),
                hooks: installHooks,
                copyToWorktree
            });

            try {
                const existing = await findOpenPullRequest(sandbox);
                if (existing) {
                    return existing;
                }

                const implement = await sandbox.run({
                    name: "implementer",
                    maxIterations: 100,
                    agent: sandcastle.codex("gpt-6.2-sol", { effort: "medium" }),
                    promptFile: "./.sandcastle/implement-prompt.md",
                    promptArgs: {
                        TASK_ID: issue.id,
                        ISSUE_TITLE: issue.title,
                        BRANCH: issue.branch
                    }
                });

                if (!implement.completionSignal) {
                    throw new Error("Implementation did not report completion");
                }
                // A previous run may already have committed this ticket's changes.
                if (!isAheadOfHead(issue.branch)) {
                    throw new Error("The ticket branch has no commits to publish");
                }

                const review = await sandbox.run({
                    name: "reviewer",
                    maxIterations: 1,
                    agent: sandcastle.codex("gpt-6.2-sol", { effort: "medium" }),
                    promptFile: "./.sandcastle/review-prompt.md",
                    promptArgs: { TASK_ID: issue.id, BRANCH: issue.branch }
                });
                if (!review.completionSignal) {
                    throw new Error("Review did not report completion");
                }

                await sandbox.run({
                    name: "publish-pr",
                    maxIterations: 1,
                    agent: sandcastle.codex("gpt-6.2-sol", { effort: "medium" }),
                    promptFile: "./.sandcastle/pr-prompt.md",
                    promptArgs: {
                        TASK_ID: issue.id,
                        ISSUE_TITLE: issue.title,
                        BRANCH: issue.branch
                    }
                });

                const pullRequest = await findOpenPullRequest(sandbox);
                if (!pullRequest) {
                    throw new Error("No open pull request was found after publication");
                }
                return pullRequest;
            } finally {
                await sandbox.close();
            }
        })
    );

    for (const [i, outcome] of settled.entries()) {
        const { id, branch } = issues[i];
        if (outcome.status === "rejected") {
            console.error(`  ✗ #${id} (${branch}) failed: ${outcome.reason}`);
            process.exitCode = 1;
        } else {
            console.log(`  #${id}: ${outcome.value}`);
        }
    }
}

console.log("\nSandcastle finished.");
