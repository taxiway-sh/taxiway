# Model catalog updates

The daily (23:37 UTC) and manually dispatched **Prepare model catalog update** workflow prepares one draft pull request on `automation/model-catalog`. It never merges changes or updates a running lab. Repository settings must allow GitHub Actions to create pull requests. No provider credentials are needed.

Run the same preparation locally:

```sh
go run ./cmd/model-catalog-update -report /tmp/model-catalog-review.md
go run ./cmd/model-catalog-update -write -report /tmp/model-catalog-review.md
```

Without `-write`, the command reports its proposal. With `-write`, it updates `infra/gateway/litellm/models.yaml` atomically only when model entries change. An unchanged run leaves the catalog byte-for-byte intact. Existing routing settings, defaults, comments, and supported old models are preserved. New entries inherit existing settings for their provider; the tool creates no new credential routes.

## Sources and review

The updater requires all six public sources: the [Codex structured catalog](https://github.com/openai/codex/blob/main/codex-rs/models-manager/models.json), [ChatGPT models](https://learn.chatgpt.com/docs/models), [Anthropic overview](https://platform.claude.com/docs/en/models/overview), [Anthropic deprecations](https://platform.claude.com/docs/en/about-claude/model-deprecations), model metadata bundled with the gateway's pinned final [LiteLLM release](https://github.com/BerriAI/litellm/releases), and the LiteLLM release inventory. The pin is read from `internal/cli/lab_gateway.go`; metadata from newer final releases is fetched to explain skipped candidates. Fetch, parse, schema, and incomplete-source errors produce no catalog update or PR. Source hashes and links appear in the review report.

A ChatGPT retirement notice the updater cannot read, or that names only a family such as "GPT-5.6", does not stop the update. It changes no lifecycle, and the report lists it, and each section under it, under **Retirement notices to review**. The workflow then fails after preparing the review. While a notice is listed, no new ChatGPT model is added; other providers go on.

To settle a notice, open a pull request of your own, not the automation's: record the retirement of its models in the catalog, and add a line to [`read-notices.txt`](https://github.com/taxiway-sh/taxiway/blob/main/internal/modelupdate/read-notices.txt) with the notice's key from the report, then the IDs of the models it retires separated by commas, or `none`, then an optional `#` comment. A model's ID is its `upstream` in the catalog. For a model the catalog does not have, it is the name in the notice, in lower case with hyphens for spaces: `gpt-5.6-terra` for "GPT-5.6 Sol and Terra".

- The notice stays listed until each of these models is `retired` or has a retirement date in the catalog, even if the page drops or rewords it first.
- It also stays listed when an ID is in neither the notice nor the catalog, or names a family, such as `gpt-5.6`, instead of one model.
- A line that does not follow this format, or a second line for the same key, stops the updater, and the unit tests fail.
- A listed model missing from the catalog is not added, even once the notice has left the page. Keep the line, and delete it only if the retirement is cancelled.

The key covers the notice's own text, its heading and the headings above it: when one of them changes, the notice is listed again if the updater still detects it. Some wordings are not detected, such as a past retirement with its date last or a model named without its version, so an absent notice does not prove that a model stays available.

Candidate selection, lifecycle rules and the review of the draft PR are owned by the [model catalog review](https://github.com/taxiway-sh/taxiway/blob/main/.agents/skills/taxiway-upstream/references/model-catalog.md) of the [`taxiway-upstream`](https://github.com/taxiway-sh/taxiway/blob/main/.agents/skills/taxiway-upstream/SKILL.md) skill.

## Offline reproduction

Place a complete source set in a directory using these filenames:

```text
codex.txt
chatgpt.txt
anthropic.txt
deprecations.txt
litellm.txt
releases.txt
gateway.txt
```

JSON sources retain their public JSON schema; documentation sources use their Markdown endpoint (`.md`). `gateway.txt` contains the gateway image declaration, for example `image: litellm/litellm:1.106.3`; `litellm.txt` contains that final release's metadata. When candidates are missing from it, also supply `litellm-v<version>.txt` for each newer final release in `releases.txt`, in ascending version order until every skipped candidate has matching metadata or the inventory is exhausted. Development, release-candidate, draft and prerelease entries need no metadata fixture.

All fixture files use the same strict parsers as online data. Pass `-fixtures /path/to/sources -as-of 2026-10-02` to reproduce retirement calculations at a chosen UTC date. Reports identify the canonical sources and hash the supplied data; fixtures do not prove current public availability. Do not commit downloaded snapshots, local reports, or generated lab state.

```sh
go test ./internal/modelupdate ./cmd/model-catalog-update
```

No provider credentials are needed. In GitHub Actions, the updater uses the workflow token only for `https://api.github.com` to avoid shared-runner anonymous rate limits. Other source hosts receive no authentication header.
