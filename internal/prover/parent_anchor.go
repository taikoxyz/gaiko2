package prover

import (
	"bytes"
	"fmt"

	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/taikoxyz/gaiko2/internal/protocol"
)

func validateInheritedCheckpoints(
	parent shastaManifestParentContext,
	proof *protocol.ParentAnchorProof,
	checkpoints []anchorV4CheckpointView,
) error {
	if proof == nil {
		return fmt.Errorf("missing parent_anchor_proof for inherited checkpoints")
	}
	nodes := orderedProofNodes(proof.ProofNodes)
	raw, err := trie.VerifyProof(parent.Header.TxHash, rlp.AppendUint64(nil, 0), &nodes)
	if err != nil {
		return fmt.Errorf("verify parent transaction 0: %w", err)
	}
	if len(nodes) != 0 {
		return fmt.Errorf("unused parent anchor proof nodes")
	}
	if len(raw) == 0 || !bytes.Equal(raw, proof.Transaction) {
		return fmt.Errorf("parent anchor proof does not match transaction 0")
	}

	var tx types.Transaction
	if err := tx.UnmarshalBinary(raw); err != nil {
		return fmt.Errorf("decode parent transaction 0: %w", err)
	}
	checkpoint, err := decodeAnchorV4Checkpoint(tx.Data())
	if err != nil {
		return fmt.Errorf("decode parent anchor: %w", err)
	}
	if checkpoint.blockNumber != parent.AnchorBlockNumber {
		return fmt.Errorf("parent anchor block number mismatch: expected %d got %d", parent.AnchorBlockNumber, checkpoint.blockNumber)
	}
	for i, inherited := range checkpoints {
		if inherited != checkpoint {
			return fmt.Errorf("inherited checkpoint %d does not match parent anchor", i)
		}
	}
	return nil
}

// VerifyProof looks up nodes by hash. Only expose the next node on the root-to-leaf path.
type orderedProofNodes []hexutil.Bytes

func (nodes orderedProofNodes) Has(key []byte) (bool, error) {
	return len(nodes) > 0 && bytes.Equal(crypto.Keccak256(nodes[0]), key), nil
}

func (nodes *orderedProofNodes) Get(key []byte) ([]byte, error) {
	if ok, _ := nodes.Has(key); !ok {
		return nil, fmt.Errorf("missing proof node %x", key)
	}
	node := (*nodes)[0]
	*nodes = (*nodes)[1:]
	return node, nil
}
