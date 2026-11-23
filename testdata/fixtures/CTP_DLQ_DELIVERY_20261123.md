# OC DLQ Delivery Fixtures

These are synthetic callbacks and recorded private Unix-socket Redis outputs,
not real Feitai account messages. Never publish them to a business route.
Only the JSON files below were copied byte-for-byte from the supplied evidence;
no private configuration, SDK, executable or broker state is included.

| Fixture | Source under reference | SHA256 |
| --- | --- | --- |
| oc_ctp_dlq_delivery_redis_20261123.json | oc_ctp_dlq_delivery_20261123/isolated-redis-verified/redis-cases.json | bfc53c80e0b53e0c4314af63d3184f5515d12065279b29710dcbcc0d9e275d25 |
| oc_ctp_dlq_release_redis_20261123.json | oc_ctp_handshake_dlq_release_20261123/isolated-redis/redis-cases.json | fe812705a1de05a3ed78ba871b81a6369332fa0be198159ca361a8b8b3e549fa |
| oc_ctp_dlq_release_summary_20261123.json | oc_ctp_handshake_dlq_release_20261123/release_summary.json | 429f4dd70720683bb52720c59c69fabbef6f7d39047f139c265fc33fbace6a01 |

The delivery run predates the fixed commit and reports a modified 6ed385e tree.
The release run reports clean commit 872187121517d32866b02b99e63705f82da671e2,
but explicitly says no host package was generated and no deployment occurred.
Build paths/hashes in the summary describe OC's machine, not Relay artifacts.
Relay checked both supplied 13-file checksum manifests; that is not a rebuild
or independent verification of OC's crash injection or remote executable.

Each report has four cases and six entries. After-publish cases contain two
identical bodies at different Stream IDs; after-confirm cases contain one.
All four cases intentionally reuse one synthetic session and sequence under
different fictional accounts/gateways. A message ID alone is not a global key.
The callback payload has missing native business fields and historical fixture
times by design; preserve them rather than constructing a standard order.

Relay tests reuse the original bodies and physical keys only in disposable
local Redis/PG, verifying durable raw receipt, cursor takeover and isolation.
They do not replay SDK calls, certify production readiness or treat raw receipt
as an order terminal, an account baseline or economic reconciliation.
