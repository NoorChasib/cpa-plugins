package canon

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/mask"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func TestMultipartRequiresFinalBoundary(t *testing.T) {
	const ct = "multipart/form-data; boundary=b"
	const field = "--b\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\nvalue\r\n"
	for _, end := range []string{"--b--", "--b--\r\n", "--b-- \t\r\nepilogue"} {
		for _, start := range []string{"", field} {
			sp := realSplit(t, Input{Format: FormatMediaPrefix + "images", ContentType: ct, Body: []byte(start + end)}, false, Options{})
			if sp.Format != FormatMultipart || sp.Skeleton == nil {
				t.Fatalf("valid closing delimiter %q fell back", end)
			}
		}
	}
	for _, value := range []string{"--other\r\nfield\r\n--other--\r\n", "--b\r\n", "--b\r\nX-Tag: --b--\r\n", field + "--b\r\n"} {
		sp := realSplit(t, Input{Format: FormatMediaPrefix + "images", ContentType: ct, Body: []byte(value)}, false, Options{})
		if sp.Format != FormatOpaque || len(sp.Pieces) != 1 || sp.Pieces[0].Kind != wire.PieceText || string(sp.Pieces[0].Bytes) != value {
			t.Errorf("invalid delimiter: format=%s pieces=%d", sp.Format, len(sp.Pieces))
		}
	}
	// A malformed multipart upload can mix a binary file with textual
	// fields. Preserve the invalid byte without exposing a valid-run canary.
	secret := "ghp_" + strings.Repeat("Ab1Cd2Ef3G", 4)[:36]
	raw := []byte("--wrong\r\nfile\xff token " + secret + " field\r\n--wrong--\r\n")
	sp := realSplit(t, Input{Format: FormatMediaPrefix + "images", ContentType: ct, Body: raw}, false, Options{})
	if sp.Format != FormatOpaque || len(sp.Pieces) != 1 || sp.Pieces[0].Kind != wire.PieceAttachment || !bytes.Contains(sp.Pieces[0].Bytes, []byte("file\xff token [masked:")) || bytes.Contains(sp.Pieces[0].Bytes, []byte(secret)) {
		t.Fatal("opaque fallback lost binary data or leaked the textual field")
	}
}

type cancelOnHit struct{ cancel context.CancelFunc }

func (m cancelOnHit) Get(wire.Hash) (string, mask.Hits, bool) { m.cancel(); return "cached", nil, true }
func (cancelOnHit) Add(wire.Hash, string, mask.Hits)          {}

func TestCancellationAtJSONCompletion(t *testing.T) {
	m := realMasker(t)
	numbers := []byte("[" + strings.Repeat("123,", 4096) + "4]")
	if out, hits, flags, err := CanonicalizeMaskedContext(newFlipCtx(1, context.Canceled), numbers, m, 0); !errors.Is(err, context.Canceled) || out != nil || hits != nil || flags != nil {
		t.Errorf("canonicalization returned %d bytes after cancellation: %v", len(out), err)
	}
	if sp, err := SplitRequest(newFlipCtx(1, context.DeadlineExceeded), Input{Format: FormatOpaque, Body: numbers}, Options{Masker: m}); !errors.Is(err, context.DeadlineExceeded) || sp != nil {
		t.Errorf("numeric split succeeded after deadline: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sp, err := SplitResponse(ctx, Input{Format: FormatOpaque, Body: []byte(`"` + strings.Repeat("x", 2048) + `"`)}, Options{Masker: m, Memo: cancelOnHit{cancel}})
	if !errors.Is(err, context.Canceled) || sp != nil {
		t.Errorf("canceled final memo hit returned a split: %v", err)
	}
}

func TestDeflateCancellationAtCompletion(t *testing.T) {
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	data := []byte(`[1,2,3]`)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	full := newFlipCtx(1000, context.Canceled)
	if got, _, ok, err := decodeBody(full, compressed.Bytes(), "deflate", 1<<20); err != nil || !ok || !bytes.Equal(got, data) {
		t.Fatal("wrapped stream did not decode")
	}
	for _, left := range []int64{full.calls.Load() - 2, full.calls.Load() - 1} {
		got, flags, ok, err := decodeBody(newFlipCtx(left, context.Canceled), compressed.Bytes(), "deflate", 1<<20)
		if !errors.Is(err, context.Canceled) || got != nil || flags != nil || ok {
			t.Errorf("post-read cancellation at %d: %d bytes ok=%v err=%v", left, len(got), ok, err)
		}
	}
}

func TestMaxDecodedInt64DoesNotOverflow(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 70<<10)
	var buf bytes.Buffer
	fw, err := flate.NewWriter(&buf, flate.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int64{math.MaxInt64, int64(len(data))} {
		got, err := inflate(t.Context(), buf.Bytes(), limit)
		if err != nil || !bytes.Equal(got, data) {
			t.Errorf("limit=%d returned %d bytes: %v", limit, len(got), err)
		}
	}
	if _, err := inflate(t.Context(), buf.Bytes(), int64(len(data))-1); !errors.Is(err, ErrBodyBudget) {
		t.Errorf("one byte over budget: %v", err)
	}
}
