package providers

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestParseHDFilmInlineDecoderAndApplySteps(t *testing.T) {
	videoURL := "https://cdn.example/path/master.m3u8?token=demo"
	reversed := []byte(videoURL)
	for left, right := 0, len(reversed)-1; left < right; left, right = left+1, right-1 {
		reversed[left], reversed[right] = reversed[right], reversed[left]
	}
	encoded := base64.StdEncoding.EncodeToString(reversed)
	html := `<script>
function dc_test(value_parts) {
  let result = value_parts.join('');
  result = atob(result);
  result = result.split('').reverse().join('');
  return result;
}
var s_test = dc_test(["` + encoded + `"]);
</script>`

	decoders := parseHDFilmInlineDecoders(html)
	if len(decoders) != 1 {
		t.Fatalf("got %d parsed decoders, want 1", len(decoders))
	}
	decoded, ok := applyHDFilmDecodeSteps(decoders[0].parts, decoders[0].steps)
	if !ok || decoded != videoURL {
		t.Fatalf("decoded URL = %q (ok=%t), want %q", decoded, ok, videoURL)
	}
	if !validHDFilmVideoURL(decoded) {
		t.Fatalf("expected decoded URL to be accepted as a video URL")
	}

	sources := extractHDFilmInlineStreams(html, "https://embed.example/player", AudioTypeDub, nil)
	if len(sources) != 1 {
		t.Fatalf("got %d streams, want 1", len(sources))
	}
	if sources[0].URL != videoURL || sources[0].Format != "hls" || !sources[0].IsHLS {
		t.Errorf("unexpected stream: %+v", sources[0])
	}
	if sources[0].Headers["Referer"] != "https://embed.example/player" || !strings.Contains(sources[0].Title, "[TR Dublaj]") {
		t.Errorf("stream is missing expected headers or audio label: %+v", sources[0])
	}
}

func TestParseHDFilmInlineDecoderTracksDynamicOperations(t *testing.T) {
	html := `<script>
function dc_steps(value_parts) {
  let result = value_parts.join('');
  result = result.replace(/[a-zA-Z]/g, (o) => String.fromCharCode((o - base + 11) % 26 + base));
  charCode = ((charCode - (123456 % (i + 7))) % 256 + 256) % 256;
  var acc = 9;
  acc = (acc + 4) % 256;
  return result;
}
var s_steps = dc_steps(["payload"]);
</script>`
	decoders := parseHDFilmInlineDecoders(html)
	if len(decoders) != 1 {
		t.Fatalf("got %d parsed decoders, want 1", len(decoders))
	}
	steps := decoders[0].steps
	if len(steps) != 3 {
		t.Fatalf("got %d operations, want 3: %+v", len(steps), steps)
	}
	want := []hdfcDecodeStep{
		{op: "rot", a: 11},
		{op: "unmix", a: 123456, b: 7},
		{op: "xor", a: 9, b: 4},
	}
	for i := range want {
		if steps[i] != want[i] {
			t.Errorf("operation %d = %+v, want %+v", i, steps[i], want[i])
		}
	}
}

func TestHDFilmSitesRegisterAsSeparateProviders(t *testing.T) {
	first, okFirst := GetByID("hdfilmcehennemi")
	second, okSecond := GetByID("hdfilmcehennemi_stremio")
	if !okFirst || !okSecond {
		t.Fatal("expected both HDFilmCehennemi providers to be registered")
	}
	if first.ID() == second.ID() || first.Name() == second.Name() {
		t.Fatalf("the HDFilmCehennemi providers must have distinct IDs and names: %q / %q", first.ID(), second.ID())
	}

	t.Setenv("HDFILMCEHENNEMI_BASE_URL", "https://www.hdfilmcehennemi.is")
	t.Setenv("HDFILMCEHENNEMI_STREMIO_BASE_URL", "https://www.hdfilmcehennemi.nl")
	if got := first.(*HDFilmCehennemiProvider).baseURL(); got != "https://www.hdfilmcehennemi.is" {
		t.Errorf(".is provider baseURL() = %q", got)
	}
	if got := second.(*HDFilmCehennemiProvider).baseURL(); got != "https://www.hdfilmcehennemi.nl" {
		t.Errorf("Stremio provider baseURL() = %q", got)
	}
}

func TestHDFilmBaseURLCanBeOverridden(t *testing.T) {
	t.Setenv("HDFILMCEHENNEMI_BASE_URL", "https://www.hdfilmcehennemi.is/")
	p := &HDFilmCehennemiProvider{}
	if got := p.baseURL(); got != "https://www.hdfilmcehennemi.is" {
		t.Fatalf("baseURL() = %q, want configured .is domain", got)
	}
}

func TestHDFilmSearchSnippets(t *testing.T) {
	p := &HDFilmCehennemiProvider{}
	items := p.parseSearchSnippets([]string{
		`<a href="https://www.hdfilmcehennemi.nl/dizi/ornek-dizi/"><h4 class="title">Örnek Dizi</h4><span class="year">2024</span><span class="type">Dizi</span></a>`,
		`<a href="https://unrelated.example/film/ignore/"><h4 class="title">Ignore</h4></a>`,
	})
	if len(items) != 1 {
		t.Fatalf("got %d items, want one trusted result", len(items))
	}
	if items[0].Title != "Örnek Dizi" || items[0].Type != MediaTypeSeries || items[0].Year != "2024" {
		t.Errorf("unexpected item: %+v", items[0])
	}
}
