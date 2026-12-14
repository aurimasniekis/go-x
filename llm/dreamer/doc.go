// Package dreamer consolidates agent memory (package llm/memory) with any
// LLM backend, the way sleep consolidates a day: it reads new evidence, asks a
// model what to change, checks every proposed change in code and stores the
// result as a proposal for review.
//
// # Dreams
//
// [Dreamer.Run] dreams once over one collection: it gathers new [Evidence]
// from its sources ([TranscriptSource] for Claude Code transcripts,
// [TextSource] for logs, [StaticSource] for a host's own items), masks secrets
// in it, and gives the backend an [Input] with the notes, the index, open
// conflict siblings, expired notes and recent reviewer feedback. The backend
// returns a [Report]: a summary, [Op] values (create, update, delete, move,
// merge, flag) citing their evidence, and [Finding] values for the host.
//
// Two backends ship:
//
//   - [Model] asks any llm/core provider (Anthropic, OpenAI, Gemini, a
//     router) for structured ops, one request per evidence chunk.
//   - [Headless] runs Claude Code (package claude/headless) in a workspace
//     folder, where it edits notes as files; the dreamer diffs the workspace
//     and accepts only edits the report lists.
//
// # Guardrails
//
// Every op passes the [Guards], enforced in code whatever the backend says:
// deletes, moves, merges and large rewrites must cite evidence the dream was
// given, other than the notes they change (a fabricated citation rejects the
// op), ops and deletes are capped,
// pinned notes and protected paths are read-only, added text passes a secret
// scan, notes must stay valid, and a workspace may hold only the changes its
// report describes. An optional [Reviewer] gets a second opinion on
// destructive ops.
//
// # Proposals and feedback
//
// The outcome is a [Proposal]: the accepted ops as a changeset against the
// base revision, the rejected ops with reasons, the findings, the cost and the
// evidence excerpts. Proposals wait for review by default; [Plan.AutoMerge]
// merges a proposal at once when every op passed. Reviewers call
// [Dreamer.Accept] (optionally for some ops only), [Dreamer.Reject] or
// [Dreamer.Comment]. Accepting is an ordinary three-way merge
// ([memory.Store.Commit]), so the collection moving on during review is
// harmless. Feedback is stored with the proposal and shown to later dreams of
// the collection, which may cite it.
//
// Proposals, feedback and evidence cursors live in a state collection of the
// same store ([WithStateScope]). Cursors advance only once a dream's
// proposal is stored, so a failed dream sees the same evidence again.
//
// # Scheduling and budgets
//
// The library schedules nothing: hosts call [Due] with what they know and
// run [Dreamer.Run] from their own scheduler. One proposal per collection is
// open at a time ([ErrDreamOpen]). [Budget] bounds the evidence, the model
// requests, the agent turns and the cost; cost control beyond it is the
// caller's.
//
// # Concurrency
//
// A Dreamer is safe for concurrent use; dreams and reviews of one collection
// are serialized within a process. Sources and backends must be safe for
// concurrent use. Package dreamertest has a scripted backend and the
// conformance suite for sources.
package dreamer
