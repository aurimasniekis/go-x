<!-- markdownlint-disable-file MD041 -- GitHub shows this template inside the PR body. -->
<!--
Title: a Conventional Commit, scoped to the module it changes. It becomes
the squash commit and the changelog entry.
  feat(ulid): add Generator.Reset
  fix(ulid): reject lowercase overflow
  feat(ulid)!: rename ID.Kind to ID.Prefix   (breaking: `!` or a BREAKING CHANGE footer)
-->

## What and why

<!-- What does this change and why is it needed? Link the issue: Fixes #123 -->

## Checklist

- [ ] `make check` passes locally (or `make check MODULE=<name>`)
- [ ] Tests cover the change, and new entry points have an `Example`
- [ ] Doc comments, the module README and the docs site are updated
- [ ] The title is a Conventional Commit with the module as scope
- [ ] Breaking changes are marked (`!` or a `BREAKING CHANGE:` footer) and explained below
- [ ] New dependencies are justified below (what, why not stdlib, health, weight)

## Breaking changes and new dependencies

<!-- Delete this section if there are none. -->
