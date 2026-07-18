# ADR 0001: Scheduling gates over a custom scheduler

## Status

Accepted

## Context

Gang scheduling needs a way to hold a group of pods back until all of them
can start. The established implementations bring their own scheduler:
Volcano ships a second scheduler with PodGroup semantics, and
scheduler-plugin approaches (coscheduling) require operating a modified
kube-scheduler. Both mean owning scheduler behavior for every pod that opts
in — placement, preemption interactions, upgrades tracking upstream — which
is a heavy operational commitment for clusters that only need "don't start
half a training job".

Kubernetes 1.27 introduced pod scheduling gates (stable in 1.30): a pod with
a non-empty `spec.schedulingGates` is invisible to the kube-scheduler, holds
no resources, and becomes schedulable the moment the last gate is removed.
Gates can only be added at pod CREATE and only removed, never re-added.

## Decision

Implement gang admission entirely with scheduling gates: a mutating webhook
(`internal/webhook/podgate.go`) injects the `scheduling.rbumg.dev/gang` gate
into labeled pods at CREATE, and the controller
(`internal/controller/gang_controller.go`) removes gates once quorum is
reached. Placement stays with the unmodified kube-scheduler; gangway only
decides *when* the scheduler gets to see the pods.

## Consequences

- No scheduler to operate, race with, or keep in step with upstream. Works
  on any conformant 1.27+ cluster, including managed ones where replacing
  the scheduler is not an option.
- Admission-time control only. Once gates are off, gangway has no further
  influence: no preemption, no reordering, no protection against the
  scheduler placing only part of the gang when capacity shifted after
  release (mitigated, not solved, by the advisory capacity check, ADR 0002).
- Because gates cannot be re-added, release is irreversible; admission must
  therefore be all-or-nothing and deliberate (ADR 0003).
- The webhook is a hard dependency for gating: pods created while it is
  unavailable are never gated (`failurePolicy: Ignore` — fails open by
  default; the objectSelector makes `Fail` a safe hardening).
- Pods gated by a gang whose Gang resource is never created wait forever;
  the Gang's `timeoutSeconds` cannot help because timeouts are driven by the
  Gang object. This is documented behavior, not a bug: the label is a
  declaration of membership in something that must exist.
