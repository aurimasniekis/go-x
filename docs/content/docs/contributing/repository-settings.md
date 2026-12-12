---
title: Repository settings
weight: 4
summary: "GitHub settings outside the repository: merges, rulesets, release token, Pages, security."
---

These GitHub settings are not stored in the repository, so they are listed
here. The `gh` commands are a reference; apply them with whatever manages
the repository's configuration.

## General

- Features: issues on; wiki, projects and discussions off.
- Pull requests: **squash merging only**, with the pull request title as the
  commit title and the pull request body as the commit message. Delete
  branches on merge, allow updating branches and allow auto-merge.

```sh
gh repo edit aurimasniekis/go-x \
  --enable-issues --enable-wiki=false --enable-projects=false --enable-discussions=false \
  --enable-squash-merge --enable-merge-commit=false --enable-rebase-merge=false \
  --delete-branch-on-merge --allow-update-branch --enable-auto-merge
gh api -X PATCH repos/aurimasniekis/go-x \
  -f squash_merge_commit_title=PR_TITLE -f squash_merge_commit_message=PR_BODY
```

The squash title matters: it is the Conventional Commit that release-please
reads.

## Labels

Issue forms, Dependabot and agents filing issues with `gh issue create
--label` use these labels. `bug` and `enhancement` exist by default; create
the others:

```sh
gh label create new-module --repo aurimasniekis/go-x --color 0E8A16 --description "Proposal for a new module"
gh label create dependencies --repo aurimasniekis/go-x --color 0366D6 --description "Dependency updates"
```

## Branch protection for `main`

A ruleset on the default branch:

- require a pull request before merging;
- require the status check **`ci-ok`** from GitHub Actions. It is the
  aggregate job of `ci.yml`, so one required check covers every module, Go
  version and mode, even as modules are added;
- require linear history;
- block force pushes and deletion.

```sh
gh api -X POST repos/aurimasniekis/go-x/rulesets --input - <<'JSON'
{
  "name": "main",
  "target": "branch",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["~DEFAULT_BRANCH"], "exclude": []}},
  "rules": [
    {"type": "pull_request", "parameters": {"required_approving_review_count": 0,
      "dismiss_stale_reviews_on_push": true, "require_code_owner_review": false,
      "require_last_push_approval": false, "required_review_thread_resolution": false}},
    {"type": "required_status_checks", "parameters": {"strict_required_status_checks_policy": false,
      "required_status_checks": [{"context": "ci-ok", "integration_id": 15368}]}},
    {"type": "required_linear_history"},
    {"type": "non_fast_forward"},
    {"type": "deletion"}
  ],
  "bypass_actors": [{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}]
}
JSON
```

`integration_id` 15368 is GitHub Actions. Actor 5 is the repository admin
role.

## Tag protection for `**/v*`

Only the release automation and admins may create release tags, and nobody
may move or delete them: the module proxy and checksum database remember
every published version. The ruleset is named `module-tags`. The pattern
uses `**` because `*` does not match `/`; module tags are `<module>/vX.Y.Z`.

```sh
gh api -X POST repos/aurimasniekis/go-x/rulesets --input - <<'JSON'
{
  "name": "module-tags",
  "target": "tag",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["refs/tags/**/v*"], "exclude": []}},
  "rules": [{"type": "creation"}, {"type": "update"}, {"type": "deletion"}],
  "bypass_actors": [
    {"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"},
    {"actor_id": RELEASE_APP_ID, "actor_type": "Integration", "bypass_mode": "always"}
  ]
}
JSON
```

## Release automation token

Pull requests opened with the default `GITHUB_TOKEN` do not trigger other
workflows, so CI (and the required `ci-ok` check) would never run on
release pull requests. `release.yml` therefore uses a GitHub App token when
these Actions secrets exist, and falls back to `GITHUB_TOKEN` otherwise:

- `RELEASE_APP_ID`: the App ID;
- `RELEASE_APP_PRIVATE_KEY`: a private key of the App.

The App needs **Contents: read and write** and **Pull requests: read and
write** on this repository. With the fallback, close and reopen a release
pull request to trigger CI on it.

## GitHub Pages

Source: **GitHub Actions** (`docs.yml` builds and deploys the site).

```sh
gh api -X POST repos/aurimasniekis/go-x/pages -f build_type=workflow
```

## Security

- Dependabot alerts and security updates on.
- Private vulnerability reporting on, which `SECURITY.md` points to.

```sh
gh api -X PUT repos/aurimasniekis/go-x/vulnerability-alerts
gh api -X PUT repos/aurimasniekis/go-x/automated-security-fixes
gh api -X PUT repos/aurimasniekis/go-x/private-vulnerability-reporting
```
