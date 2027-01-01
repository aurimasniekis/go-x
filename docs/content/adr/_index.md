---
title: Architecture decision records
weight: 30
summary: "Architecture decision records for the repository setup."
---

Each record captures one decision about how the repository works: the
context, the decision and its consequences. Records are not edited after
they are accepted; a later record supersedes an earlier one.

| ADR | Decision | Status |
| --- | -------- | ------ |
| [0001](0001-multi-module-layout.md) | One Go module per library in one repository | Accepted |
| [0002](0002-dependency-tiers.md) | Foundation and feature tiers, enforced by a manifest check | Accepted |
| [0003](0003-release-tooling.md) | release-please in manifest mode for per-module releases | Accepted |
| [0004](0004-tool-pinning.md) | Pin developer tools with `tool` directives, one module per tool | Accepted |
| [0005](0005-docs-generator.md) | Hugo with the Hextra theme for the documentation site | Accepted |
| [0006](0006-go-version-policy.md) | Support only the latest Go release | Accepted |
| [0007](0007-nested-module-paths.md) | Related modules may share a parent directory | Accepted, amended by 0009 |
| [0008](0008-module-docs-sections.md) | Each module gets a docs section with guides and generated examples | Accepted |
| [0009](0009-core-package-name.md) | A `<parent>/core` module may take its parent's package name | Accepted |

To add a record, copy the structure of an existing one, use the next number
and link it from this table.
