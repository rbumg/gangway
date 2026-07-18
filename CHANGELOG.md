# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.1.0] - 2026-07-18

### Added

- `Gang` CRD (`scheduling.rbumg.dev/v1alpha1`) declaring all-or-nothing
  admission for a group of pods, with printer columns for minMember, gated
  count, and phase.
- Mutating admission webhook that injects the `scheduling.rbumg.dev/gang`
  scheduling gate into pods labeled `scheduling.rbumg.dev/gang: <name>` at
  CREATE, keeping them invisible to the kube-scheduler.
- Quorum admission: once `minMember` gated members exist, the controller
  flips the gang to `Ready` and removes every member's gate in one reconcile
  pass; below quorum, none. Crash-safe via status-first flip and convergent
  gate stripping.
- Advisory capacity pre-check: `resourceEstimate x minMember` compared
  against free allocatable capacity across schedulable nodes; permissive on
  check errors by default, `--strict-capacity` to invert.
- Timeouts for gangs that never reach quorum, with `Keep`, `Delete`, and
  `Release` policies ending in the `TimedOut`/`Released` terminal phases.
- Straggler handling: pods created after admission (restarts) are released
  immediately for `Ready` gangs.
- Finalizer that strips remaining gates when a Gang is deleted, so pods are
  never stranded behind a gate nothing removes.
- Generated CRD, RBAC, and webhook manifests; manager Deployment; webhook
  Service and cert-manager Certificate; self-signed cert script; sample
  Gang + Job; Dockerfile, Makefile, and CI workflow (vet, lint,
  race-enabled tests).

[Unreleased]: https://github.com/rbumg/gangway/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/rbumg/gangway/releases/tag/v0.1.0
