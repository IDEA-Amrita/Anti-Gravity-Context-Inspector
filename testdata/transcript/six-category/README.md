# Six-category SyntheticComposite fixtures

These files are entirely synthetic. They exercise the package-internal
`SyntheticComposite` profile only and do not establish production identity.

Synthetic record identity is the exact decoded tuple `(step_index, source,
type)`. The complete `compact.jsonl` and `full.jsonl` pair is the happy path.
Pending-tail and append-completed files are separate so the happy path remains
a complete snapshot. The two `*-pending.jsonl` files deliberately have no final
LF. The append-completed files start with those exact pending bytes.

`expected.json` is an independently specified oracle for record identities,
block order, categories, offsets, truncation, and full-only markers. Production
category classification and token weighting remain outside Phase 3A.
