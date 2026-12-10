package prover

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rlp"
)

type boundaryParent struct {
	Number            uint64 `json:"number"`
	Timestamp         uint64 `json:"timestamp"`
	GasLimit          uint64 `json:"gas_limit"`
	AnchorBlockNumber uint64 `json:"anchor_block_number"`
}

type boundaryBlock struct {
	Number            uint64 `json:"number"`
	Timestamp         uint64 `json:"timestamp"`
	Coinbase          string `json:"coinbase"`
	AnchorBlockNumber uint64 `json:"anchor_block_number"`
	GasLimit          uint64 `json:"gas_limit"`
	TransactionsRLP   string `json:"transactions_rlp_hex"`
	Forced            bool   `json:"is_forced_inclusion"`
}

type boundaryHeader struct {
	GasLimit          uint64 `json:"gas_limit"`
	ExtraData         string `json:"extra_data_hex"`
	AnchorBlockNumber uint64 `json:"anchor_block_number"`
	TransactionsRLP   string `json:"transactions_rlp_hex"`
	AnchorFirst       bool   `json:"anchor_first"`
}

type boundaryOutput struct {
	ExtractedManifests []string         `json:"extracted_manifests_rlp_hex"`
	SourceBlockCounts  []int            `json:"source_block_counts"`
	Blocks             []boundaryBlock  `json:"blocks"`
	Headers            []boundaryHeader `json:"headers"`
	NextParent         boundaryParent   `json:"next_parent"`
}

type boundarySource struct {
	Forced     bool    `json:"is_forced_inclusion"`
	HasBlobs   bool    `json:"has_blobs"`
	Offset     uint64  `json:"offset"`
	PayloadHex *string `json:"payload_hex"`
}

type boundaryProposal struct {
	Timestamp          uint64 `json:"timestamp"`
	OriginBlockNumber  uint64 `json:"origin_block_number"`
	Proposer           string `json:"proposer"`
	ProposalID         uint64 `json:"proposal_id"`
	BasefeeSharingPctg uint8  `json:"basefee_sharing_pctg"`
}

type boundaryCase struct {
	Name     string           `json:"name"`
	Category string           `json:"category"`
	ChainID  uint64           `json:"chain_id"`
	Proposal boundaryProposal `json:"proposal"`
	Parent   boundaryParent   `json:"parent"`
	Sources  []boundarySource `json:"sources"`
	Expected boundaryOutput   `json:"expected"`
}

func (c boundaryCase) vectorName() string { return c.Name }

type forkSelectionCase struct {
	Name              string `json:"name"`
	ChainID           uint64 `json:"chain_id"`
	ProposalTimestamp uint64 `json:"proposal_timestamp"`
	PayloadHex        string `json:"payload_hex"`
	ExpectedManifest  string `json:"expected_manifest_rlp_hex"`
}

func (c forkSelectionCase) vectorName() string { return c.Name }

func boundaryHex(t *testing.T, encoded string) []byte {
	t.Helper()
	if strings.ToLower(encoded) != encoded {
		t.Fatalf("vector hex must be lowercase: %q", encoded)
	}
	raw, err := hex.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode vector hex: %v", err)
	}
	return raw
}

func boundaryRLPHex(t *testing.T, value any) string {
	t.Helper()
	encoded, err := rlp.EncodeToBytes(value)
	if err != nil {
		t.Fatalf("encode RLP: %v", err)
	}
	return hex.EncodeToString(encoded)
}

type boundarySourceBlobs struct {
	blobs  []hexutil.Bytes
	hashes []common.Hash
}

// Sources repeat across cases and corpora; each distinct payload is committed once.
var boundaryBlobCache sync.Map

// boundaryBlobs supplies blob availability only. Decoding, commitments and hash binding run in
// production code, which sees committed blobs exactly as a GuestInput carries them.
func boundaryBlobs(t *testing.T, source boundarySource) boundarySourceBlobs {
	t.Helper()
	key := "invalid-blob-encoding"
	if source.PayloadHex != nil {
		key = *source.PayloadHex
	}
	if cached, ok := boundaryBlobCache.Load(key); ok {
		return cached.(boundarySourceBlobs)
	}

	var encoded boundarySourceBlobs
	if source.PayloadHex == nil {
		// A committed blob with an invalid encoding version, not a missing sidecar.
		blob := make([]byte, shastaBytesPerBlob)
		blob[1] = shastaBlobEncodingVersion + 1
		encoded.blobs = append(encoded.blobs, blob)
	} else {
		// Offsets at the first-blob boundary can span multiple decoded blobs.
		payload := boundaryHex(t, *source.PayloadHex)
		for len(payload) > 0 || len(encoded.blobs) == 0 {
			size := min(len(payload), shastaBlobMaxDataSize)
			encoded.blobs = append(encoded.blobs, encodeTestKonaBlob(t, payload[:size]))
			payload = payload[size:]
		}
	}
	for _, blob := range encoded.blobs {
		_, hash, err := deriveBlobCommitmentAndHash(blob)
		if err != nil {
			t.Fatalf("commit fixture blob: %v", err)
		}
		encoded.hashes = append(encoded.hashes, hash)
	}
	boundaryBlobCache.Store(key, encoded)
	return encoded
}

// boundaryGuestInputView carries a vector through the GuestInput JSON boundary, so proposal and
// data-source parsing, uint24/uint48 bounds and blob hash binding are production checks.
func boundaryGuestInputView(
	t *testing.T,
	chainID uint64,
	proposal boundaryProposal,
	sources []boundarySource,
	blobTimestamp uint64,
) *GuestInputView {
	t.Helper()
	type blobSlice struct {
		BlobHashes []common.Hash `json:"blobHashes"`
		Offset     uint64        `json:"offset"`
		Timestamp  uint64        `json:"timestamp"`
	}
	type derivationSource struct {
		IsForcedInclusion bool      `json:"isForcedInclusion"`
		BlobSlice         blobSlice `json:"blobSlice"`
	}
	proposalSources := make([]derivationSource, 0, len(sources))
	dataSources := make([]json.RawMessage, 0, len(sources))
	for _, source := range sources {
		slice := blobSlice{BlobHashes: []common.Hash{}, Offset: source.Offset, Timestamp: blobTimestamp}
		blobs := []hexutil.Bytes{}
		if source.HasBlobs {
			encoded := boundaryBlobs(t, source)
			slice.BlobHashes, blobs = encoded.hashes, encoded.blobs
		}
		proposalSources = append(proposalSources, derivationSource{IsForcedInclusion: source.Forced, BlobSlice: slice})
		dataSources = append(dataSources, boundaryJSON(t, map[string]any{"tx_data_from_blob": blobs}))
	}
	taiko := boundaryJSON(t, map[string]any{
		"proposal_event": map[string]any{
			"proposal": map[string]any{
				"id":                             proposal.ProposalID,
				"timestamp":                      proposal.Timestamp,
				"endOfSubmissionWindowTimestamp": 0,
				"proposer":                       common.BytesToAddress(boundaryHex(t, proposal.Proposer)),
				"parentProposalHash":             common.Hash{},
				"originBlockNumber":              proposal.OriginBlockNumber,
				"originBlockHash":                common.Hash{},
				"basefeeSharingPctg":             proposal.BasefeeSharingPctg,
				"sources":                        proposalSources,
			},
		},
	})
	view := &GuestInputView{GuestInputChainID: chainID, TaikoRaw: taiko, DataSourcesRaw: dataSources}
	if err := ValidateGuestInputBlobSources(view); err != nil {
		t.Fatalf("validate blob sources: %v", err)
	}
	return view
}

func boundaryJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode guest input JSON: %v", err)
	}
	return encoded
}

// deriveBoundaryVector runs production extraction, preparation (forced cardinality, inheritance and
// source validation), parent advancement, header gas/extraData and candidate assembly. The signed
// anchor is replaced by one distinctive transaction whose position is observed. Header candidates
// are the pre-execution manifest transactions. Assembly filters the fixture transactions by chain ID.
// Proposals shaped as the Inbox emits them must also pass the proposal-level anchor check.
func deriveBoundaryVector(t *testing.T, c boundaryCase) boundaryOutput {
	t.Helper()
	view := boundaryGuestInputView(t, c.ChainID, c.Proposal, c.Sources, c.Proposal.Timestamp)
	proposal, err := decodeGuestInputTaikoProposal(view.TaikoRaw)
	if err != nil {
		t.Fatalf("decode proposal: %v", err)
	}
	_, maxBlocks, err := shastaDerivationConfig(c.ChainID, proposal.Timestamp)
	if err != nil {
		t.Fatalf("derivation config: %v", err)
	}
	config, err := chainConfigFor(c.ChainID)
	if err != nil {
		t.Fatalf("chain config: %v", err)
	}
	parent := shastaManifestParentContext{
		Header: &types.Header{
			Number:   new(big.Int).SetUint64(c.Parent.Number),
			Time:     c.Parent.Timestamp,
			GasLimit: c.Parent.GasLimit,
		},
		AnchorBlockNumber: c.Parent.AnchorBlockNumber,
	}
	anchor := types.NewTx(&types.LegacyTx{Nonce: 0xfeed, Gas: shastaAnchorGasLimit, Data: []byte("boundary-anchor")})
	extraData := hex.EncodeToString(encodeShastaManifestExtraData(proposal.BasefeeSharingPctg, proposal.ID))

	derived, err := deriveManifestSources(context.Background(), view, proposal, parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Sources) == 0 {
		if err := ValidateGuestInputManifestBinding(view); err == nil || err.Error() != "proposal sources must not be empty" {
			t.Fatalf("empty guest proposal: %v", err)
		}
	}

	var got boundaryOutput
	var anchors []uint64
	offset := 0
	for sourceIndex, source := range proposal.Sources {
		dataSource, err := decodeBlobSourceData(view.DataSourcesRaw[sourceIndex])
		if err != nil {
			t.Fatalf("decode data source %d: %v", sourceIndex, err)
		}
		extracted, err := extractSourceManifest(dataSource, source, maxBlocks)
		if err != nil {
			t.Fatalf("extract source %d: %v", sourceIndex, err)
		}
		got.ExtractedManifests = append(got.ExtractedManifests, boundaryRLPHex(t, extracted))

		span := derived.spans[sourceIndex]
		got.SourceBlockCounts = append(got.SourceBlockCounts, span.blockCount)
		for _, block := range derived.blocks[offset : offset+span.blockCount] {
			next := nextManifestParent(parent, block)
			candidates, err := manifestCandidateTransactions(context.Background(), config, next.Header, anchor, block.Transactions)
			if err != nil {
				t.Fatalf("assemble candidates: %v", err)
			}
			// Corpus candidates are signed transfers. Gaiko filters other chain IDs before replay.
			var eligible types.Transactions
			for _, tx := range block.Transactions {
				if !tx.Protected() || tx.ChainId().Cmp(config.ChainID) == 0 {
					eligible = append(eligible, tx)
				}
			}
			if len(candidates) == 0 || !slices.EqualFunc(candidates[1:], eligible, func(a, b *types.Transaction) bool {
				return a.Hash() == b.Hash()
			}) {
				t.Fatal("assembled candidates differ from the eligible manifest transactions")
			}
			transactions := boundaryRLPHex(t, block.Transactions)
			got.Blocks = append(got.Blocks, boundaryBlock{
				Number:            next.Header.Number.Uint64(),
				Timestamp:         block.Timestamp,
				Coinbase:          hex.EncodeToString(block.Coinbase[:]),
				AnchorBlockNumber: block.AnchorBlockNumber,
				GasLimit:          block.GasLimit,
				TransactionsRLP:   transactions,
				Forced:            span.isForcedInclusion,
			})
			got.Headers = append(got.Headers, boundaryHeader{
				GasLimit:          next.Header.GasLimit,
				ExtraData:         extraData,
				AnchorBlockNumber: block.AnchorBlockNumber,
				TransactionsRLP:   transactions,
				AnchorFirst:       candidates[0].Hash() == anchor.Hash(),
			})
			anchors = append(anchors, block.AnchorBlockNumber)
			parent = next
		}
		offset += span.blockCount
	}
	if offset != len(derived.blocks) {
		t.Fatal("source block counts do not cover derived blocks")
	}
	if isInboxSourceOrder(proposal.Sources) {
		if err := validateSourceAwareManifestAnchors(
			anchors, derived.spans, c.Parent.AnchorBlockNumber, proposal.OriginBlockNumber, c.ChainID,
		); err != nil {
			t.Fatalf("proposal anchors: %v", err)
		}
	}
	parent = derived.nextParent
	got.NextParent = boundaryParent{
		Number:            parent.Header.Number.Uint64(),
		Timestamp:         parent.Header.Time,
		GasLimit:          parent.Header.GasLimit,
		AnchorBlockNumber: parent.AnchorBlockNumber,
	}
	return got
}

// isInboxSourceOrder reports forced sources followed by one proposer source; other orders are
// abstract model inputs.
func isInboxSourceOrder(sources []shastaDerivationSourceView) bool {
	if len(sources) == 0 || sources[len(sources)-1].IsForcedInclusion {
		return false
	}
	for _, source := range sources[:len(sources)-1] {
		if !source.IsForcedInclusion {
			return false
		}
	}
	return true
}

func compareBoundaryOutput(want, got boundaryOutput) error {
	if !slices.Equal(want.ExtractedManifests, got.ExtractedManifests) {
		return fmt.Errorf("extracted manifests: want %v, got %v", want.ExtractedManifests, got.ExtractedManifests)
	}
	if !slices.Equal(want.SourceBlockCounts, got.SourceBlockCounts) {
		return fmt.Errorf("source block counts: want %v, got %v", want.SourceBlockCounts, got.SourceBlockCounts)
	}
	if len(want.Blocks) != len(got.Blocks) || len(want.Headers) != len(got.Headers) {
		return fmt.Errorf(
			"block/header count: want %d/%d, got %d/%d",
			len(want.Blocks), len(want.Headers), len(got.Blocks), len(got.Headers),
		)
	}
	for i, block := range want.Blocks {
		if block != got.Blocks[i] {
			return fmt.Errorf("block[%d]: want %+v, got %+v", i, block, got.Blocks[i])
		}
	}
	for i, header := range want.Headers {
		if header != got.Headers[i] {
			return fmt.Errorf("header[%d]: want %+v, got %+v", i, header, got.Headers[i])
		}
	}
	if want.NextParent != got.NextParent {
		return fmt.Errorf("next parent: want %+v, got %+v", want.NextParent, got.NextParent)
	}
	return nil
}

func runBoundaryVectors(t *testing.T, cases []boundaryCase) {
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if err := compareBoundaryOutput(c.Expected, deriveBoundaryVector(t, c)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Removing an extraction, cardinality, inheritance or metadata check, or changing parent
// advancement, candidate order, anchor position, header gas or extraData must fail a vector.
func TestDerivationBoundaryVectors(t *testing.T) {
	runBoundaryVectors(t, loadDerivationCorpus[boundaryCase](t, "boundary_cases.json", 151))
}

// The Lean model's expected outputs for the 151 golden inputs and 63 generated source/state combinations.
func TestDerivationModelVectors(t *testing.T) {
	runBoundaryVectors(t, loadDerivationCorpus[boundaryCase](t, "expected.json", 214))
}

// Sources without blobs or past the offset limit must default before blob data is consulted.
func TestDerivationBoundaryExtractionGuards(t *testing.T) {
	guards := 0
	for _, c := range loadDerivationCorpus[boundaryCase](t, "boundary_cases.json", 151) {
		for i, source := range c.Sources {
			if source.HasBlobs && source.Offset <= shastaMaxManifestOffset {
				continue
			}
			guards++
			t.Run(fmt.Sprintf("%s/source_%d", c.Name, i), func(t *testing.T) {
				view := shastaDerivationSourceView{
					IsForcedInclusion: source.Forced,
					BlobSlice:         shastaBlobSliceView{Offset: source.Offset},
				}
				if source.HasBlobs {
					view.BlobSlice.BlobHashes = boundaryBlobs(t, source).hashes
				}
				manifest, err := extractSourceManifest(blobSourceDataView{}, view, shastaUnzenDerivationSourceLimit)
				if err != nil {
					t.Fatalf("guarded source consulted blob data: %v", err)
				}
				if !isDefaultSourceManifest(manifest) {
					t.Fatalf("guarded source did not default: %+v", manifest)
				}
			})
		}
	}
	if guards == 0 {
		t.Fatal("corpus must exercise the pre-decode guards")
	}
}

func swapFirstTwoTransactions(t *testing.T, encoded string) string {
	t.Helper()
	var txs []rlp.RawValue
	if err := rlp.DecodeBytes(boundaryHex(t, encoded), &txs); err != nil {
		t.Fatalf("decode candidates: %v", err)
	}
	txs[0], txs[1] = txs[1], txs[0]
	return boundaryRLPHex(t, txs)
}

// Each mutated expectation must be rejected at the field it changes, so the comparison
// cannot silently stop observing manifests, counts, block metadata, headers or the next parent.
func TestDerivationBoundaryMutationControls(t *testing.T) {
	for _, c := range loadDerivationCorpus[boundaryCase](t, "boundary_cases.json", 151) {
		for index, block := range c.Expected.Blocks {
			var candidates []rlp.RawValue
			if err := rlp.DecodeBytes(boundaryHex(t, block.TransactionsRLP), &candidates); err != nil {
				t.Fatalf("%s: decode candidates: %v", c.Name, err)
			}
			if len(candidates) < 2 || string(candidates[0]) == string(candidates[1]) {
				continue
			}
			got := deriveBoundaryVector(t, c)
			if err := compareBoundaryOutput(c.Expected, got); err != nil {
				t.Fatalf("%s: unmutated control failed: %v", c.Name, err)
			}
			blockField := fmt.Sprintf("block[%d]", index)
			headerField := fmt.Sprintf("header[%d]", index)
			mutations := []struct {
				name   string
				field  string
				mutate func(*boundaryOutput)
			}{
				{"extracted_manifest", "extracted manifests", func(v *boundaryOutput) { v.ExtractedManifests[0] = "c0" }},
				{"source_block_count", "source block counts", func(v *boundaryOutput) { v.SourceBlockCounts[0]++ }},
				{"timestamp", blockField, func(v *boundaryOutput) { v.Blocks[index].Timestamp++ }},
				{"forced_flag", blockField, func(v *boundaryOutput) { v.Blocks[index].Forced = !v.Blocks[index].Forced }},
				{"candidate_order", blockField, func(v *boundaryOutput) {
					v.Blocks[index].TransactionsRLP = swapFirstTwoTransactions(t, v.Blocks[index].TransactionsRLP)
				}},
				{"header_candidates", headerField, func(v *boundaryOutput) {
					v.Headers[index].TransactionsRLP = swapFirstTwoTransactions(t, v.Headers[index].TransactionsRLP)
				}},
				{"header_gas", headerField, func(v *boundaryOutput) { v.Headers[index].GasLimit++ }},
				{"extra_data", headerField, func(v *boundaryOutput) { v.Headers[index].ExtraData += "00" }},
				{"anchor_target", headerField, func(v *boundaryOutput) { v.Headers[index].AnchorBlockNumber++ }},
				{"anchor_first", headerField, func(v *boundaryOutput) { v.Headers[index].AnchorFirst = false }},
				{"next_parent", "next parent", func(v *boundaryOutput) { v.NextParent.Timestamp++ }},
			}
			for _, mutation := range mutations {
				t.Run(mutation.name, func(t *testing.T) {
					want := c.Expected
					want.ExtractedManifests = slices.Clone(want.ExtractedManifests)
					want.SourceBlockCounts = slices.Clone(want.SourceBlockCounts)
					want.Blocks = slices.Clone(want.Blocks)
					want.Headers = slices.Clone(want.Headers)
					mutation.mutate(&want)
					err := compareBoundaryOutput(want, got)
					if err == nil || !strings.HasPrefix(err.Error(), mutation.field+":") {
						t.Fatalf("mutation must be rejected at %q, got %v", mutation.field, err)
					}
				})
			}
			return
		}
	}
	t.Fatal("corpus must contain two distinct candidate transactions for the ordering mutations")
}

func loadForkSelectionCases(t *testing.T) []forkSelectionCase {
	t.Helper()
	return loadDerivationCorpus[forkSelectionCase](t, "fork_selection_cases.json", 12)
}

// extractForkSelectionVector returns the production-selected block cap and an extractor for
// that source. The blob slice time differs from the proposal time, which alone selects the cap.
func extractForkSelectionVector(t *testing.T, c forkSelectionCase) (int, func(maxBlocks int) string) {
	t.Helper()
	payload := c.PayloadHex
	view := boundaryGuestInputView(
		t,
		c.ChainID,
		boundaryProposal{
			Timestamp:  c.ProposalTimestamp,
			Proposer:   strings.Repeat("99", common.AddressLength),
			ProposalID: 8,
		},
		[]boundarySource{{HasBlobs: true, PayloadHex: &payload}},
		7,
	)
	proposal, err := decodeGuestInputTaikoProposal(view.TaikoRaw)
	if err != nil {
		t.Fatalf("decode proposal: %v", err)
	}
	dataSource, err := decodeBlobSourceData(view.DataSourcesRaw[0])
	if err != nil {
		t.Fatalf("decode data source: %v", err)
	}
	_, maxBlocks, err := shastaDerivationConfig(c.ChainID, proposal.Timestamp)
	if err != nil {
		t.Fatalf("derivation config: %v", err)
	}
	return maxBlocks, func(maxBlocks int) string {
		manifest, err := extractSourceManifest(dataSource, proposal.Sources[0], maxBlocks)
		if err != nil {
			t.Fatalf("extract source: %v", err)
		}
		return boundaryRLPHex(t, manifest)
	}
}

// Mainnet and Hoodi proposals one second either side of Unzen select the 192- or 768-block cap.
func TestDerivationForkSelectionVectors(t *testing.T) {
	for _, c := range loadForkSelectionCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			maxBlocks, extract := extractForkSelectionVector(t, c)
			if got := extract(maxBlocks); got != c.ExpectedManifest {
				t.Fatalf("manifest RLP %s, want %s", got, c.ExpectedManifest)
			}
		})
	}
}

// A selector fixed to either cap must fail exactly the vectors on the other side of activation.
func TestDerivationForkSelectionControls(t *testing.T) {
	cases := loadForkSelectionCases(t)
	for _, control := range []struct {
		name      string
		maxBlocks int
		rejects   []string
	}{
		{
			name:      "always_pre_unzen_cap",
			maxBlocks: shastaDerivationSourceMaxBlocks,
			rejects: []string{
				"mainnet_at_193", "mainnet_after_193", "mainnet_at_768",
				"hoodi_at_193", "hoodi_after_193", "hoodi_at_768",
			},
		},
		{
			name:      "always_unzen_cap",
			maxBlocks: shastaUnzenDerivationSourceLimit,
			rejects:   []string{"mainnet_before_193", "hoodi_before_193"},
		},
	} {
		t.Run(control.name, func(t *testing.T) {
			var rejected []string
			for _, c := range cases {
				_, extract := extractForkSelectionVector(t, c)
				if extract(control.maxBlocks) != c.ExpectedManifest {
					rejected = append(rejected, c.Name)
				}
			}
			if !slices.Equal(rejected, control.rejects) {
				t.Fatalf("fixed cap rejected %v, want %v", rejected, control.rejects)
			}
		})
	}
}
