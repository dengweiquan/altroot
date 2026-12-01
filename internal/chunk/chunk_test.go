package chunk

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math/rand"
	"testing"
)

// testData is a deterministic pseudo-random buffer (seeded PRNG),
// large enough to span many chunks at the default parameters.
func testData(n int) []byte {
	r := rand.New(rand.NewSource(42))
	b := make([]byte, n)
	_, _ = r.Read(b)
	return b
}

func hashesOf(chunks [][]byte) []string {
	out := make([]string, len(chunks))
	for i, c := range chunks {
		sum := sha256.Sum256(c)
		out[i] = hex.EncodeToString(sum[:])
	}
	return out
}

func TestDeterministic(t *testing.T) {
	data := testData(6 << 20)
	p := DefaultParams()
	a := Split(data, p)
	b := Split(data, p)
	ha, hb := hashesOf(a), hashesOf(b)
	if len(ha) != len(hb) {
		t.Fatalf("两次切分块数不同: %d vs %d", len(ha), len(hb))
	}
	for i := range ha {
		if ha[i] != hb[i] {
			t.Fatalf("块 %d 哈希不同（切分不确定）", i)
		}
	}
	// Boundaries must not depend on how the reader dribbles bytes:
	// feed the same data one byte at a time.
	drip := &dripReader{b: data}
	c := NewChunker(drip, p)
	var joined []byte
	n := 0
	for {
		ck, err := c.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		joined = append(joined, ck...)
		n++
	}
	if n != len(a) {
		t.Fatalf("滴喂切分块数 %d, 期望 %d", n, len(a))
	}
	if !bytes.Equal(joined, data) {
		t.Fatal("块拼回与原文不一致")
	}
	// Reassembled sizes: all chunks but the last within [Min, Max].
	total := 0
	for i, ck := range a {
		total += len(ck)
		if i < len(a)-1 && (len(ck) < p.Min || len(ck) > p.Max) {
			t.Fatalf("块 %d 大小 %d 越界 [%d, %d]", i, len(ck), p.Min, p.Max)
		}
	}
	if total != len(data) {
		t.Fatalf("块总长 %d != 原文 %d", total, len(data))
	}
	t.Logf("%d 字节切成 %d 块", len(data), len(a))
}

type dripReader struct {
	b []byte
	i int
}

func (r *dripReader) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	p[0] = r.b[r.i]
	r.i++
	return 1, nil
}

func TestResyncAfterInsert(t *testing.T) {
	p := DefaultParams()
	data := testData(8 << 20)
	base := hashesOf(Split(data, p))
	// Insert 1 KiB in the middle.
	var mod []byte
	mid := len(data) / 3
	mod = append(mod, data[:mid]...)
	mod = append(mod, testData(1024)...)
	mod = append(mod, data[mid:]...)
	got := hashesOf(Split(mod, p))
	set := map[string]bool{}
	for _, h := range base {
		set[h] = true
	}
	reused := 0
	for _, h := range got {
		if set[h] {
			reused++
		}
	}
	frac := float64(reused) / float64(len(base))
	t.Logf("原 %d 块，改后 %d 块，复用 %d（%.0f%%）", len(base), len(got), reused, frac*100)
	if frac < 0.8 {
		t.Fatalf("插入 1KiB 后复用率 %.2f < 0.8（未重同步）", frac)
	}
}

func TestSmallAndEmpty(t *testing.T) {
	p := DefaultParams()
	if got := Split(nil, p); len(got) != 0 {
		t.Fatalf("空输入应 0 块, 得 %d", len(got))
	}
	small := testData(100)
	got := Split(small, p)
	if len(got) != 1 || !bytes.Equal(got[0], small) {
		t.Fatalf("小输入应为单块原文")
	}
	exact := testData(p.Min)
	if got := Split(exact, p); len(got) != 1 {
		t.Fatalf("恰为 Min 的输入应为单块, 得 %d", len(got))
	}
}
