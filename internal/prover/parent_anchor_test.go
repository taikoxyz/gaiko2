package prover

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/ethereum/go-ethereum/trie/trienode"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/taikoxyz/gaiko2/internal/protocol"
)

func transactionBytes(t *testing.T, tx *types.Transaction) []byte {
	t.Helper()
	raw, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func parentTransactionProof(t *testing.T, txs [][]byte, index int) (common.Hash, *protocol.ParentAnchorProof) {
	t.Helper()
	tr := trie.NewEmpty(triedb.NewDatabase(rawdb.NewMemoryDatabase(), nil))
	for i, raw := range txs {
		if err := tr.Update(rlp.AppendUint64(nil, uint64(i)), raw); err != nil {
			t.Fatal(err)
		}
	}
	var nodes trienode.ProofList
	if err := tr.Prove(rlp.AppendUint64(nil, uint64(index)), &nodes); err != nil {
		t.Fatal(err)
	}
	proof := &protocol.ParentAnchorProof{Transaction: txs[index]}
	for _, node := range nodes {
		proof.ProofNodes = append(proof.ProofNodes, []byte(node))
	}
	return tr.Hash(), proof
}

func TestParentAnchorProofSharedVector(t *testing.T) {
	data, err := os.ReadFile("../../testdata/parent_anchor_proof.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		protocol.ShastaGuestInput
		TransactionsRoot common.Hash `json:"transactions_root"`
		BlockNumber      uint64      `json:"block_number"`
		BlockHash        common.Hash `json:"block_hash"`
		StateRoot        common.Hash `json:"state_root"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	parent := shastaManifestParentContext{
		Header:            &types.Header{TxHash: v.TransactionsRoot},
		AnchorBlockNumber: v.BlockNumber,
	}
	checkpoint := anchorV4CheckpointView{blockNumber: v.BlockNumber, blockHash: v.BlockHash, stateRoot: v.StateRoot}
	if err := validateInheritedCheckpoints(parent, v.ParentAnchorProof, []anchorV4CheckpointView{checkpoint}); err != nil {
		t.Fatal(err)
	}

	f := newManifestBindingFixture(t)
	configureMainnetPreUnzenManifestFixture(t, f)
	f.anchorBlockNumber = v.BlockNumber
	f.anchorCheckpointBlockHash = v.BlockHash
	f.anchorCheckpointStateRoot = v.StateRoot
	txs := types.Transactions{decodeTestTransaction(t, f.anchorTxJSON(t))}
	for i := range 128 {
		raw := manifestUserTxJSONWithGasAndFeeCap(t, f.chainID, uint64(i), testAddress("33"), 24_000, 20_000_000)
		txs = append(txs, decodeTestTransaction(t, raw))
	}
	if root := types.DeriveSha(txs, trie.NewStackTrie(nil)); root != v.TransactionsRoot {
		t.Fatalf("shared transactions root %s, want %s", v.TransactionsRoot, root)
	}
}

func TestValidateAnchorL1LinkageInheritedCheckpoints(t *testing.T) {
	f := newManifestBindingFixture(t)
	f.anchorBlockNumber = f.originBlockNumber - 1
	view := f.view(t)
	proposal := shastaProposalView{OriginBlockNumber: f.originBlockNumber, OriginBlockHash: f.originBlockHash}
	normal := anchorV4CheckpointView{
		blockNumber: f.anchorBlockNumber,
		blockHash:   f.anchorCheckpointBlockHash,
		stateRoot:   f.anchorCheckpointStateRoot,
	}
	inherited := anchorV4CheckpointView{
		blockNumber: f.originBlockNumber - shastaMaxAnchorOffset - 1,
		blockHash:   common.HexToHash(testHash("ab")),
		stateRoot:   common.HexToHash(testHash("cd")),
	}
	input := anchorInput(t, inherited.blockNumber, inherited.blockHash, inherited.stateRoot)
	txs := [][]byte{transactionBytes(t, types.NewTx(&types.DynamicFeeTx{Data: input}))}
	for i := range 128 {
		raw := manifestUserTxJSON(t, f.chainID, uint64(i), testAddress("33"))
		txs = append(txs, transactionBytes(t, decodeTestTransaction(t, raw)))
	}

	for _, tc := range []struct {
		name        string
		checkpoints []anchorV4CheckpointView
		spans       []manifestAnchorSourceSpan
	}{
		{"stalled", []anchorV4CheckpointView{inherited, inherited}, []manifestAnchorSourceSpan{{blockCount: 2}}},
		{"forced prefix", []anchorV4CheckpointView{inherited, inherited, normal}, []manifestAnchorSourceSpan{
			{isForcedInclusion: true, blockCount: 1}, {isForcedInclusion: true, blockCount: 1}, {blockCount: 1},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := shastaManifestParentContext{Header: f.parentHeader, AnchorBlockNumber: inherited.blockNumber}
			// Index 128 is the first nonzero key with the same high nibble as RLP(0).
			for _, n := range []int{1, 127, 128, 129} {
				parent.Header.TxHash, view.Raw.ParentAnchorProof = parentTransactionProof(t, txs[:n], 0)
				if err := validateAnchorL1Linkage(view, proposal, tc.checkpoints, tc.spans, parent); err != nil {
					t.Fatalf("%d parent transactions: %v", n, err)
				}
			}
			for name, mutate := range map[string]func(*anchorV4CheckpointView){
				"number": func(c *anchorV4CheckpointView) { c.blockNumber++ },
				"hash":   func(c *anchorV4CheckpointView) { c.blockHash[0] ^= 1 },
				"root":   func(c *anchorV4CheckpointView) { c.stateRoot[0] ^= 1 },
			} {
				bad := append([]anchorV4CheckpointView(nil), tc.checkpoints...)
				mutate(&bad[1])
				if err := validateAnchorL1Linkage(view, proposal, bad, tc.spans, parent); err == nil {
					t.Fatalf("accepted mismatched %s on second inherited checkpoint", name)
				}
			}
			if tc.spans[0].isForcedInclusion {
				bad := append([]anchorV4CheckpointView(nil), tc.checkpoints...)
				bad[2].stateRoot[0] ^= 1
				if err := validateAnchorL1Linkage(view, proposal, bad, tc.spans, parent); err == nil {
					t.Fatal("accepted mismatched L1 checkpoint after prefix")
				}
			}
			view.Raw.ParentAnchorProof = nil
			if err := validateAnchorL1Linkage(view, proposal, tc.checkpoints, tc.spans, parent); err == nil {
				t.Fatal("accepted missing parent anchor proof")
			}
		})
	}
}

func TestOrdinaryProposalSkipsParentAnchorProof(t *testing.T) {
	view := newManifestBindingFixture(t).view(t)
	for _, fields := range []string{
		`{}`,
		`{"parent_anchor_proof":null}`,
		`{"parent_anchor_proof":{"transaction":"0x01","proof_nodes":[]}}`,
	} {
		if err := json.Unmarshal([]byte(fields), &view.Raw); err != nil {
			t.Fatal(err)
		}
		if err := ValidateGuestInputManifestBinding(view); err != nil {
			t.Fatalf("ordinary proposal with %s: %v", fields, err)
		}
	}
}

func TestValidateManifestBindingStalledParentAnchor(t *testing.T) {
	f := newManifestBindingFixture(t)
	f.originBlockNumber = f.anchorBlockNumber + shastaMaxAnchorOffset + 1
	f.lastAnchorBlockNumber = &f.anchorBlockNumber
	f.omitUserTx = true
	f.blockCoinbase = f.proposer
	f.buildL1Chain(t)
	raw := transactionBytes(t, decodeTestTransaction(t, f.anchorTxJSON(t)))
	root, proof := parentTransactionProof(t, [][]byte{raw}, 0)
	f.parentHeader.TxHash = root
	view := f.view(t)
	view.Raw.ParentAnchorProof = proof
	if err := ValidateGuestInputManifestBinding(view); err != nil {
		t.Fatal(err)
	}
	f.parentHeader.TxHash[0] ^= 1
	view = f.view(t)
	view.Raw.ParentAnchorProof = proof
	if err := ValidateGuestInputManifestBinding(view); err == nil || !strings.Contains(err.Error(), "verify parent transaction 0") {
		t.Fatalf("expected proof against wrong bound parent root to fail, got %v", err)
	}
}

func TestRejectInvalidParentAnchorProof(t *testing.T) {
	checkpoint := anchorV4CheckpointView{
		blockNumber: 900,
		blockHash:   common.HexToHash(testHash("ab")),
		stateRoot:   common.HexToHash(testHash("cd")),
	}
	input := anchorInput(t, checkpoint.blockNumber, checkpoint.blockHash, checkpoint.stateRoot)
	tx := func(data []byte) []byte { return transactionBytes(t, types.NewTx(&types.DynamicFeeTx{Data: data})) }
	anchor := tx(input)
	other := tx(make([]byte, len(input)))
	differentNonce := transactionBytes(t, types.NewTx(&types.DynamicFeeTx{Nonce: 1, Data: input}))
	wrongNumber := tx(anchorInput(t, checkpoint.blockNumber+1, checkpoint.blockHash, checkpoint.stateRoot))
	padded := append([]byte(nil), input...)
	padded[4] = 1
	for _, tc := range []struct {
		name   string
		txs    [][]byte
		index  int
		mutate func(*protocol.ParentAnchorProof)
		want   string
	}{
		{"not anchorV4", [][]byte{other}, 0, nil, "not anchorV4"},
		{"trailing calldata", [][]byte{tx(append(input, 0))}, 0, nil, "calldata length"},
		{"non-canonical padding", [][]byte{tx(padded)}, 0, nil, "non-canonical uint48"},
		{"trailing transaction bytes", [][]byte{append(anchor, 0)}, 0, nil, "decode parent transaction 0"},
		{"wrong number", [][]byte{wrongNumber}, 0, nil, "parent anchor block number"},
		{"wrong index", [][]byte{other, anchor}, 1, nil, "verify parent transaction 0"},
		{"wrong transaction", [][]byte{anchor}, 0, func(p *protocol.ParentAnchorProof) {
			p.Transaction = differentNonce
		}, "does not match transaction 0"},
		{"missing node", [][]byte{anchor}, 0, func(p *protocol.ParentAnchorProof) {
			p.ProofNodes = nil
		}, "verify parent transaction 0"},
		{"unused node", [][]byte{anchor}, 0, func(p *protocol.ParentAnchorProof) {
			p.ProofNodes = append(p.ProofNodes, p.ProofNodes[0])
		}, "unused"},
		{"reordered nodes", [][]byte{anchor, other}, 0, func(p *protocol.ParentAnchorProof) {
			p.ProofNodes[0], p.ProofNodes[1] = p.ProofNodes[1], p.ProofNodes[0]
		}, "verify parent transaction 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, proof := parentTransactionProof(t, tc.txs, tc.index)
			if tc.mutate != nil {
				tc.mutate(proof)
			}
			parent := shastaManifestParentContext{
				Header:            &types.Header{TxHash: root},
				AnchorBlockNumber: checkpoint.blockNumber,
			}
			err := validateInheritedCheckpoints(parent, proof, []anchorV4CheckpointView{checkpoint})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}
