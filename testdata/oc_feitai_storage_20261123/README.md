# OC r6 Storage Heartbeat Fixture

Source: user-supplied `reference/oc_ctp_feitai_storage_20261123/`, material
implementation `6ed385ef9c67a0095bc5d9f2418f5f2f0d620a8e`.

`heartbeat_examples.json` is copied byte-for-byte. Its SHA256 is
`46fbbb03da83a14811a27f730ae092a4db2b495c53c6fac5e4ce6e594c8a87b5`,
verified against the supplied manifest. Only these synthetic heartbeats are
tracked here; private broker state, account evidence and deployment packages
remain outside Git.

The two cases were produced by OC's runtime encoder with fake SDK/I/O, for
the original 64 MiB / 10,000-callback budget and the SQLite 512 MiB /
100,000-callback budget. Other metric limits are unchanged. The `body` values
are JSON objects, not captured Redis body strings: tests retain their exact
JSON slices, without claiming original network bytes or transport digests.

The old TEST account and fixed timestamps are synthetic context. Never publish
these examples to any account stream or use them as live execution permission.
The `backend` label is fixture metadata, not a wire field or proof of an online
storage upgrade. These examples do not establish settlement, account assets,
reconciled external callbacks, live recovery or production readiness.
