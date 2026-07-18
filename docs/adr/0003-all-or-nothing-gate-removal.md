# ADR 0003: All-or-nothing gate removal, status flip first

## Status

Accepted

## Context

Admission touches N pods but Kubernetes offers no multi-object transaction:
the controller removes gates with N individual pod updates, any of which can
fail, and the controller itself can crash between them. Scheduling gates
cannot be re-added after removal, so a half-released gang cannot be rolled
back — only rolled forward. The design question is where the authoritative
admission decision lives, so that partial failure converges to "fully
admitted" and never to "half a gang, undecided".

## Decision

Admission is a single status transition, then convergence
(`internal/controller/gang_controller.go`):

1. `admit` first flips `status.phase` to `Ready` (recording `admittedAt` and
   the `QuorumReached` condition). This one write is the decision.
2. It then strips gates from every gated member in the same reconcile pass
   via `converge`. Individual pod update failures are collected, not
   short-circuited, so one conflict cannot hold back the rest of the gang;
   the reconcile then requeues.
3. The `Ready` (and `Released`) branch of `Reconcile` re-enters `converge`
   on every pass, stripping any gate still present. This same path releases
   stragglers — pods recreated after admission, which the webhook gated
   again — immediately, and finishes releases interrupted by a crash.

Below quorum, no gate is ever removed. There is no partial admission state
in the API.

## Consequences

- The decision is atomic even though the execution is not: after the status
  flip, every future reconcile drives toward zero gated members, regardless
  of crashes or conflicts in between.
- Had the order been reversed (strip first, flip after), a crash between the
  two would leave released pods and a Pending gang whose gated count fell
  below quorum — a state the quorum rule would then misread. Flipping first
  removes that misreading structurally rather than special-casing it.
- Members are released together but scheduled independently; gangway
  guarantees simultaneous *eligibility*, not simultaneous *placement*
  (ADR 0001, ADR 0002).
- `status.gatedPods` can briefly read stale (set to the pre-release count,
  then zeroed after convergence); it is a progress indicator, not an input
  to any decision.
- Stragglers are gated by the webhook and released one reconcile later — a
  short guaranteed-transient gate rather than webhook-side Gang lookups,
  keeping the webhook stateless and the admission logic in one place.
