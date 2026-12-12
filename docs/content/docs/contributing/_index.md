---
title: Contributing
weight: 5
---

Start with the repository's `CONTRIBUTING.md` for the workflow: fork,
branch, `make check`, pull request. The pages here go deeper:

- [Adding a module](adding-a-module.md)
- [Releasing](releasing.md), including the order of releases between
  modules that depend on each other
- [Dependencies](dependencies.md): adding or upgrading one
- [Repository settings](repository-settings.md): branch protection, merge
  settings, Pages and tag protection

## Definition of done

A change is done when:

- `make check` passes;
- exported API is documented, with an `Example` for new entry points;
- tests cover the change (CI requires 80% patch coverage);
- the pull request title is a Conventional Commit with the module as the
  scope (`feat(ulid): add Generator.Reset`). It becomes the squash commit and
  the changelog entry;
- docs are updated: the module README, its doc comments, and this site when
  behaviour or process changes.
