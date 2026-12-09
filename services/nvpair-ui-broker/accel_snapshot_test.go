// SPDX-FileCopyrightText: Copyright (c) 2026 Jarrett Simerson
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"nvpair-shared/noderec"
)

// A pinned peer's AI 100 reaches the desktop and the TUI through the broker's
// hardware snapshot (#179), with its vendor, kind and utilization unchanged.
// The scheduler and the node view both read those fields.
func TestDiscoverySnapshot_CarriesAPinnedPeersAccelerator(t *testing.T) {
	var output bytes.Buffer
	broker := &Broker{codec: NewCodec(&output), store: newDiscoveryStore()}
	broker.store.Upsert(EnrichedNode{
		HostUUID: "peer", DiscoveryRecordID: "mdns:peer", IdentityVerification: noderec.IdentityPinned,
		Trusted: true,
	}, sourceScanner)
	principal := "peer"
	info := noderec.NodeInfo{
		HostUUID: "peer", ClusterUUID: &principal,
		GPUs: []GPUInfo{
			{Name: "NVIDIA RTX A4500", Vendor: "nvidia", Kind: "gpu", UtilizationPercent: 20},
			{
				Name: "Qualcomm Cloud AI PCIe Ultra", Vendor: "qualcomm", Kind: "accelerator",
				DeviceID: "qaic:serial:62891", VramBytes: 128 << 30, UtilizationPercent: 100,
			},
		},
		TelemetryValid: true,
	}
	receivedAt := time.Now()
	_, ok := broker.store.AcceptInfo(noderec.NodeInfoEvent{
		HostUUID: "peer", DiscoveryRecordID: "mdns:peer", IdentityVerification: noderec.IdentityPinned,
		ClusterUUID: principal, Info: info,
	}, receivedAt)
	require.True(t, ok, "the broker refused a pinned peer's hardware")
	requestID := json.RawMessage(`1`)

	broker.handleMessage(&Message{JSONRPC: "2.0", ID: &requestID, Method: "discovery:subscribe"})

	codec := NewCodec(&output)
	_, err := codec.Read() // the subscription acknowledgment
	require.NoError(t, err)
	baseline, err := codec.Read()
	require.NoError(t, err)
	var nodes []AvailableNode
	require.NoError(t, json.Unmarshal(baseline.Params, &nodes))
	require.Len(t, nodes, 1)
	require.NotNil(t, nodes[0].Info)
	assert.Equal(t, info.GPUs, nodes[0].Info.GPUs)
}
