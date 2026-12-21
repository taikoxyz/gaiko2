# Proposal Fixtures

## Retained local legacy fixture

`shasta_request_taiko_mainnet_proposal_2222_l2_5412225_5412416.json` is the
retained local legacy unit and protocol fixture. It uses request
`schema: "raiko2-shasta-request-v1"` and carries the full `guest_input`.

It was adapted from a historical Raiko GuestInput and predates Unzen. Keep its
data and existing tests unchanged. Shared offline upgrade regressions use the
external Unzen-or-later fixtures described below.

The historical replay-only v1 fixture was removed. Current v1 proposal requests
must include `payload.guest_input`.

## Shared parent anchor proof

[`parent_anchor_proof.json`](parent_anchor_proof.json) contains the same proof and
expected checkpoint as the Raiko test fixture. `TestParentAnchorProofSharedVector`
reconstructs the transactions root from a signed mainnet `anchorV4` call and
128 synthetic user transactions. Index 128 shares the first nibble of its RLP
key with index zero, so the proof for index zero contains three trie nodes.

## External offline proposal regressions

[zkgas-bench](https://github.com/taikoxyz/zkgas-bench) owns the shared Unzen-or-later
offline GuestInput fixtures, provenance, checksums, and semantic expected results.
Gaiko owns request adaptation, case selection, replay, and assertions. Acquire and
verify a fixed fixture revision using its README before running the test; the
test never downloads data. Keep downloaded inputs and adapted requests outside
this repository. The checked-in unit fixture above remains hermetic and does not
require access to the external repository.

First adapt the verified canonical GuestInput using Raiko's existing adapter:

```bash
cd <raiko2-checkout>
cargo run -p raiko2-prover --no-default-features --example dump_gaiko2_shasta_fixture -- \
  ../fixture-cache/guest-input.json \
  ../fixture-cache/gaiko-request.json
```

The adapter materializes shared witnesses into Gaiko's request representation.
Do not merely wrap raw GuestInput JSON in a request envelope. Preserve the
fixture's original `proof_carry_data`, including its prover and verifier context;
changing carry changes the public commitment.

Use the fixed fixture checkout's recorded expected proposal public commitment
file directly, or a byte-for-byte copy verified against that revision. For
[mainnet-unzen-proposal-41455-v1](https://github.com/taikoxyz/zkgas-bench/tree/main/fixtures/regressions/mainnet-unzen-proposal-41455-v1),
the file is
`fixtures/regressions/mainnet-unzen-proposal-41455-v1/expected/public-output.txt`.
It contains one `0x`-prefixed, 32-byte hexadecimal value. With the fixed fixture
checkout at `../zkgas-bench`, run the opt-in native regression from Gaiko:

```bash
cd <gaiko2-checkout>
fixture_dir="$(cd ../fixture-cache && pwd)"
fixture_case="$(cd ../zkgas-bench/fixtures/regressions/mainnet-unzen-proposal-41455-v1 && pwd)"
GAIKO2_OFFLINE_REGRESSION_REQUEST="$fixture_dir/gaiko-request.json" \
GAIKO2_OFFLINE_REGRESSION_EXPECTED_OUTPUT_FILE="$fixture_case/expected/public-output.txt" \
  go test -count=1 ./internal/prover -run '^TestOfflineProposalFixture$'
```

Use absolute environment paths because Go runs the test from its package
directory. With both variables unset, the test skips. Empty or incomplete
configuration, unreadable files, invalid JSON or requests, malformed commitments,
replay errors, and a `result.input` mismatch fail the test. A wrong, well-formed
expected commitment must fail even when replay succeeds.

The test explicitly selects native mode regardless of ambient service settings.
It runs real stateless execution and produces a mock signature with the published
native key. This is execution plus mock signing, not a TEE proof: it loads no TEE
keys, contacts no RPC, and submits no proofs. Compare the semantic public
commitment, not proof bytes or performance measurements. Online regression may
follow current software and chain data separately from these frozen inputs.

## Shared derivation vectors

[`derivation-vectors.ref`](../derivation-vectors.ref) pins the taiko-mono commit used by CI.
Gaiko reads four files from its `testdata/derivation_vectors` directory.

| File                        | Cases | Checks                                                          |
| --------------------------- | ----: | --------------------------------------------------------------- |
| `manifest_cases.json`       |   136 | Manifest extraction, defaulting and decoded RLP                         |
| `boundary_cases.json`       |   151 | Independently authored Unzen boundaries                         |
| `expected.json`             |   214 | Lean-generated outputs for the 151 inputs and 63 combinations   |
| `fork_selection_cases.json` |    12 | 192- or 768-block cap selected by the proposal's L1 time        |

The boundary adapter in `internal/prover/boundary_vectors_test.go` sends each case through
the GuestInput JSON boundary, blob hash binding, source extraction (including forced cardinality),
metadata inheritance and validation, parent advancement, header gas and
extraData, and candidate assembly. Inbox-shaped proposals must also pass the
proposal-level anchor check. It compares extracted manifests, per-source block counts,
derived blocks, header plans and the next parent. Signed anchors, witness execution and
parent anchor proofs are outside the scope of these derivation vectors.

The corpus records transaction order before execution and contains signed, non-blob transfers.
The adapter checks the manifest bytes and requires candidate assembly to retain exactly the
transfers signed for the fixture chain, in order. Gaiko also filters blob transactions and
invalid signatures during assembly. These fixtures do not exercise those filters.

Mutation controls require each corrupted expected field to fail at that field. A block cap
fixed at 192 or 768 must fail exactly the fork-selection cases on the other side of Unzen.

Run from the gaiko2 root with a sibling taiko-mono clone containing the pinned commit:

```bash
git -C ../taiko-mono worktree add --detach /tmp/gaiko2-vectors "$(cat derivation-vectors.ref)"
export GAIKO2_DERIVATION_VECTORS_DIR=/tmp/gaiko2-vectors/testdata/derivation_vectors
go test -count=1 ./internal/prover -run '^Test(Derivation|ManifestVectors)'
```

`GAIKO2_DERIVATION_VECTORS_DIR` may also name a taiko-mono checkout's
`testdata/derivation_vectors`. Without it, these tests skip, except under `CI`, where they
fail. To move to a newer corpus, update the commit in `derivation-vectors.ref`.

Replay a nightly artifact with `TAIKO_DERIVATION_FUZZ_CORPUS=/absolute/path/to/expected.json go test -count=1 ./internal/prover -run '^TestSeededDerivationVectors$' -v`.
