package live

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNativeEPGParseAndNowNext(t *testing.T) {
	now := time.Now().UTC()
	t1 := now.Add(-15 * time.Minute).Format("20060102150405 +0000")
	t2 := now.Add(45 * time.Minute).Format("20060102150405 +0000")
	t3 := now.Add(105 * time.Minute).Format("20060102150405 +0000")

	xmlBody := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<tv>
  <channel id="fox.tr"><display-name>FOX HD</display-name></channel>
  <channel id="TRT1.tr"><display-name>TRT 1</display-name></channel>
  <programme start="%s" stop="%s" channel="fox.tr">
    <title>Kizil Goncalar</title>
    <desc>Test aciklama</desc>
  </programme>
  <programme start="%s" stop="%s" channel="fox.tr">
    <title>Sonraki Program</title>
  </programme>
  <programme start="%s" stop="%s" channel="TRT1.tr">
    <title>Ana Haber</title>
  </programme>
</tv>`, t1, t2, t2, t3, t1, t2)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, xmlBody)
	}))
	defer ts.Close()

	SetEPGCacheDir("")
	SetEPGSourcesForTest([]string{ts.URL})
	defer SetEPGSourcesForTest(nil)

	ctx := context.Background()
	gz := GetGuideGzip(ctx)
	if len(gz) == 0 {
		t.Fatalf("expected non-empty guide.xml.gz")
	}
	gr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatalf("invalid gzip: %v", err)
	}
	rawXML, _ := io.ReadAll(gr)
	_ = gr.Close()
	if !strings.Contains(string(rawXML), `id="NOW.tr"`) {
		t.Fatalf("expected fox.tr alias to map to NOW.tr, got:\n%s", string(rawXML))
	}

	items := GetEPGNowNext(ctx, "tv:NOW.tr")
	if len(items) != 1 || items[0].Now == nil || items[0].Now.Title != "Kizil Goncalar" {
		t.Fatalf("unexpected Now/Next for NOW.tr: %+v", items)
	}
	if items[0].Next == nil || items[0].Next.Title != "Sonraki Program" {
		t.Fatalf("expected Next programme for NOW.tr, got: %+v", items[0])
	}
}
