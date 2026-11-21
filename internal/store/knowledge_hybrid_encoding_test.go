package store

import (
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/woyin/orangecast/internal/provider"
)

// The stored compact payload is the only row form the loader trusts without
// re-quantizing, so every malformed header must fail closed instead of scoring
// garbage. These cases pin the admission checks that the cold-load path relies on.
func TestDecodeStoredSemanticVectorRejectsMalformedPayload(t *testing.T) {
	const dimensions = 64
	values := syntheticUnitVector(dimensions, 7)
	var maxAbs float32
	for _, v := range values {
		maxAbs = max(maxAbs, float32(math.Abs(float64(v))))
	}
	blob := encodeStoredSemanticVector(values, maxAbs)
	decoded, err := decodeStoredSemanticVector(blob, make([]int8, dimensions))
	if err != nil {
		t.Fatalf("合法紧凑行被拒: %v", err)
	}
	if len(decoded.Codes) != dimensions || decoded.Scale <= 0 {
		t.Fatalf("解码结果不完整: %+v", decoded)
	}
	if score := compactSemanticScore(decoded, values); math.Abs(score-1) > .01 {
		t.Fatalf("编解码后自身相似度 %.4f 偏离 1", score)
	}

	patch := func(offset int, bits uint32) []byte {
		out := append([]byte(nil), blob...)
		binary.LittleEndian.PutUint32(out[offset:], bits)
		return out
	}
	cases := []struct {
		name string
		blob []byte
		dst  []int8
	}{
		{name: "维度为零", blob: blob, dst: make([]int8, 0)},
		{name: "维度超上限", blob: blob, dst: make([]int8, provider.EmbeddingMaxDimensions+1)},
		{name: "载荷长度不足", blob: blob[:len(blob)-1], dst: make([]int8, dimensions)},
		{name: "载荷长度多余", blob: append(append([]byte(nil), blob...), 0), dst: make([]int8, dimensions)},
		{name: "维度头不一致", blob: patch(4, uint32(dimensions-1)), dst: make([]int8, dimensions)},
		{name: "缩放为零", blob: patch(6, 0), dst: make([]int8, dimensions)},
		{name: "缩放为无穷", blob: patch(6, math.Float32bits(float32(math.Inf(1)))), dst: make([]int8, dimensions)},
		{name: "范数为 NaN", blob: patch(10, math.Float32bits(float32(math.NaN()))), dst: make([]int8, dimensions)},
		{name: "范数偏离单位", blob: patch(10, math.Float32bits(.25)), dst: make([]int8, dimensions)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeStoredSemanticVector(tc.blob, tc.dst); !errors.Is(err, ErrInvalidEditorialState) {
				t.Fatalf("损坏载荷未被拒绝: %v", err)
			}
		})
	}
}

// Row detection must separate the compact payload from the older float32 layout by
// the magic and the exact length, so a truncated float32 row never parses as OCV1.
func TestStoredSemanticVectorDiscriminatesLayouts(t *testing.T) {
	const dimensions = 8
	values := syntheticUnitVector(dimensions, 3)
	var maxAbs float32
	for _, v := range values {
		maxAbs = max(maxAbs, float32(math.Abs(float64(v))))
	}
	if !storedSemanticVector(encodeStoredSemanticVector(values, maxAbs), dimensions) {
		t.Fatal("紧凑行未被识别")
	}
	if storedSemanticVector(make([]byte, dimensions*4), dimensions) {
		t.Fatal("float32 行被误认为紧凑行")
	}
	if storedSemanticVector(encodeStoredSemanticVector(values, maxAbs), dimensions*4) {
		t.Fatal("维度不符的紧凑行被识别")
	}
}
