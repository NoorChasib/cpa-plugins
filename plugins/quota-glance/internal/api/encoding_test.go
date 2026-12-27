package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/aggregate"
)

func TestSummaryEncoding(t *testing.T) {
	for _, name := range []string{"summary", "summary-degraded"} {
		data, err := os.ReadFile("../../testdata/golden/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var doc aggregate.Document
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		a := newTestAPI()
		a.Publish(doc, Health{})
		for _, path := range []string{summaryPath, tokenPath} {
			res := get(a, path, bearer(testToken))
			if res.StatusCode != 200 || !bytes.Equal(res.Body, data) {
				t.Errorf("%s at %s: got status %d, %d bytes, want %d exact golden bytes", name, path, res.StatusCode, len(res.Body), len(data))
			}
			if res.Headers.Get("ETag") != fmt.Sprintf(`"%x"`, sha256.Sum256(data)) {
				t.Errorf("%s: ETag doesn't match body", name)
			}
		}
	}
}
