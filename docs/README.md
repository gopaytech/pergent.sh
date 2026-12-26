# Documentation

**Start here**

| | |
| --- | --- |
| [How it works](concepts/how-it-works.md) | The flow of a review, and every feature |
| [Install](setup/install.md) | Requirements, the Helm chart, exposing it |
| [Development](development.md) | Build, test, publish the chart |

**Setup**

| | |
| --- | --- |
| [GitHub](setup/github.md) | Create the review App, approvals, branch protection |
| [GitLab project settings](setup/gitlab.md) | Settings that make the approval a real gate |
| [Config reference](reference/configuration.md) | Every config key and environment variable |
| [Troubleshooting a failed review](setup/troubleshooting.md) | Find a review's Job and pod, and what each failed step means |
| [Review API](setup/review-api.md) | Let another system ask for reviews |
| [Upgrading](upgrading.md) | What to do for each release, and how to roll back |

**Concepts**

| | |
| --- | --- |
| [Dashboard](concepts/dashboard.md) | Sign-in, teams, repositories, readiness, audit log |
| [Roles](concepts/roles.md) | Who can do what: admin, maintainer, viewer, and how teams onboard repositories |
| [Skills and instructions](concepts/skills.md) | How a review picks its skills, the skill library and team skills |
| [Path rules](concepts/rules.md) | Checklists per kind of file, added to the review that runs on it, never blocking |
| [Knowledge base](concepts/knowledge-base.md) | A model finds the tickets and design docs that a merge request refers to, through MCP servers, and the review reads them |
| [Commands](concepts/commands.md) | `@<bot> review`, `review failed`, `dismiss` |
| [How approval works](concepts/approval.md) | When pergent.sh approves, and when it takes it back |
| [Models](concepts/models.md) | Global and team models, review models, and the backup model when a key is out of quota or credit |
| [Multi review (experimental)](concepts/multi-review.md) | A review run by 1 to 5 reviewers at the same time and merged by a judge (off by default) |
| [Security scan](concepts/security-scan.md) | A whole-repository security audit of the default branch, started by hand, with findings you can dismiss |
| [Usage](concepts/usage.md) | Where the model tokens go |
| [Metrics](concepts/metrics.md) | Prometheus metrics |
| [High availability](concepts/high-availability.md) | Run several replicas: how to turn it on, what it needs, and which pod leads |
| [Skill results](concepts/skill-results.md) | What became of each skill's findings |
| [Inline findings](concepts/inline-findings.md) | Findings as threads on the diff |
| [Incremental reviews](concepts/incremental-reviews.md) | Review only what changed |
| [Quiet reviews](concepts/quiet-reviews.md) | Fewer nitpicks, shorter comments |
| [Comment layout](concepts/comment-layout.md) | Choose what the review comment shows |
| [Learn from dismissals](concepts/learn-from-dismissals.md) | Teach reviews what isn't a problem |
| [Linked repositories](concepts/linked-repositories.md) | Check a change against the repositories that depend on it |
| [Deleted and renamed files](concepts/deleted-files.md) | Review the lines a change deletes, and what still uses them |
| [CI jobs](concepts/ci-jobs.md) | Read the results of chosen CI jobs, and gate approval on them |
| [Code graph (experimental)](concepts/code-graph.md) | Give reviews the callers and callees of the changed code (off by default) |
| [Trusted authors](concepts/trusted-authors.md) | Who gets reviewed without being started |
| [Monthly token quota](concepts/token-quota.md) | A ceiling on the tokens an instance or repository spends |
| [What a Job can and cannot see](concepts/job-isolation.md) | How a review is sandboxed |
| [Run on Agent Substrate (optional)](concepts/substrate.md) | Run reviews and scans as Substrate actors that hold no secret, and how to set it up |
| [Fork merge requests](concepts/fork-merge-requests.md) | Changes from forks |
| [Pausing and removing a repository](concepts/switching-off.md) | What's paused, what's removed and what's kept |

**Reference**

| | |
| --- | --- |
| [HTTP routes](reference/http-routes.md) | Every route and who uses it |
| [Limits](reference/limits.md) | What pergent.sh doesn't do |
| [OpenAPI](../openapi.yaml) | The API spec |
