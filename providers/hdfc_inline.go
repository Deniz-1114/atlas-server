package providers

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// The dynamic decoder strategy here follows the approach in the MIT-licensed
// HDFilmCehennemi Stremio addon by enXov, adapted for Atlas's Go provider API:
// https://github.com/Batuhan4/hdfilmcehennemi-stremio

type hdfcDecodeStep struct {
	op    string
	a, b  int
}

type hdfcInlineDecoder struct {
	parts []string
	steps []hdfcDecodeStep
}

var (
	hdfcDecoderFunctionRe = regexp.MustCompile(`(?s)function\s+(dc_[\w$]+)\s*\(\s*[\w$]+\s*\)\s*\{(.*?)\n\}`)
	hdfcQuotedStringRe    = regexp.MustCompile(`"(?:\\.|[^"\\])*"`)
	hdfcDecoderStepsRe    = regexp.MustCompile(`(?s)=\s*atob\(\s*result\s*\)|result\.split\(''\)\.reverse\(\)\.join\(''\)|\(o\s*-\s*base\s*\+\s*(\d+)\)\s*%\s*26|charCode\s*-\s*\((\d+)\s*%\s*\(i\s*\+\s*(\d+)\)\)|(?:var|let)\s+acc\s*=\s*(\d+)[\s\S]{0,240}?acc\s*=\s*\(\s*acc\s*\+\s*(\d+)\s*\)\s*%\s*256`)
)

// parseHDFilmInlineDecoders reads the decoder's ordered operations and the
// encoded argument array from each inline dc_* function/call-site pair.
func parseHDFilmInlineDecoders(html string) []hdfcInlineDecoder {
	matches := hdfcDecoderFunctionRe.FindAllStringSubmatch(html, 12)
	decoders := make([]hdfcInlineDecoder, 0, len(matches))
	for _, functionMatch := range matches {
		if len(functionMatch) < 3 {
			continue
		}
		callRe := regexp.MustCompile(regexp.QuoteMeta(functionMatch[1]) + `\(\s*\[([^\]]+)\]\s*\)`)
		callMatch := callRe.FindStringSubmatch(html)
		if len(callMatch) < 2 {
			continue
		}
		quotedParts := hdfcQuotedStringRe.FindAllString(callMatch[1], 100)
		if len(quotedParts) == 0 {
			continue
		}
		parts := make([]string, 0, len(quotedParts))
		for _, quoted := range quotedParts {
			var part string
			if json.Unmarshal([]byte(quoted), &part) == nil {
				parts = append(parts, part)
			}
		}
		if len(parts) == 0 {
			continue
		}

		steps := make([]hdfcDecodeStep, 0, 8)
		for _, stepMatch := range hdfcDecoderStepsRe.FindAllStringSubmatch(functionMatch[2], 24) {
			switch {
			case strings.Contains(stepMatch[0], "atob"):
				steps = append(steps, hdfcDecodeStep{op: "base64"})
			case strings.Contains(stepMatch[0], "reverse"):
				steps = append(steps, hdfcDecodeStep{op: "reverse"})
			case stepMatch[1] != "":
				shift, _ := strconv.Atoi(stepMatch[1])
				steps = append(steps, hdfcDecodeStep{op: "rot", a: shift})
			case stepMatch[2] != "" && stepMatch[3] != "":
				magic, _ := strconv.Atoi(stepMatch[2])
				offset, _ := strconv.Atoi(stepMatch[3])
				steps = append(steps, hdfcDecodeStep{op: "unmix", a: magic, b: offset})
			case stepMatch[4] != "" && stepMatch[5] != "":
				seed, _ := strconv.Atoi(stepMatch[4])
				increment, _ := strconv.Atoi(stepMatch[5])
				steps = append(steps, hdfcDecodeStep{op: "xor", a: seed, b: increment})
			}
		}
		if len(steps) > 0 {
			decoders = append(decoders, hdfcInlineDecoder{parts: parts, steps: steps})
		}
	}
	return decoders
}

func applyHDFilmDecodeSteps(parts []string, steps []hdfcDecodeStep) (string, bool) {
	result := strings.Join(parts, "")
	for _, step := range steps {
		switch step.op {
		case "base64":
			decoded, ok := decodeHDFilmBase64(result)
			if !ok {
				return "", false
			}
			result = string(decoded) // the site decoder treats decoded bytes as Latin-1
		case "reverse":
			data := []byte(result)
			for left, right := 0, len(data)-1; left < right; left, right = left+1, right-1 {
				data[left], data[right] = data[right], data[left]
			}
			result = string(data)
		case "rot":
			data := []byte(result)
			shift := step.a % 26
			for i, char := range data {
				switch {
				case char >= 'A' && char <= 'Z':
					data[i] = byte((int(char-'A')+shift+26)%26) + 'A'
				case char >= 'a' && char <= 'z':
					data[i] = byte((int(char-'a')+shift+26)%26) + 'a'
				}
			}
			result = string(data)
		case "unmix":
			data := []byte(result)
			if step.b <= 0 {
				return "", false
			}
			for i, char := range data {
				data[i] = byte((int(char) - (step.a % (i + step.b))%256 + 256) % 256)
			}
			result = string(data)
		case "xor":
			data := []byte(result)
			acc := step.a % 256
			for i, cipherByte := range data {
				acc = (acc + step.b) % 256
				data[i] = cipherByte ^ byte(acc)
				acc = (acc + int(cipherByte)) % 256
			}
			result = string(data)
		default:
			return "", false
		}
	}
	return result, true
}

func decodeHDFilmBase64(value string) ([]byte, bool) {
	value = strings.Join(strings.Fields(value), "")
	value = strings.NewReplacer("-", "+", "_", "/").Replace(value)
	if remainder := len(value) % 4; remainder != 0 {
		value += strings.Repeat("=", 4-remainder)
	}
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
	}
	return decoded, err == nil
}

func validHDFilmVideoURL(raw string) bool {
	raw = strings.TrimSpace(strings.NewReplacer(`\/`, `/`, `\u0026`, `&`, `&amp;`, `&`).Replace(raw))
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return false
	}
	lower := strings.ToLower(parsed.Path)
	return strings.Contains(lower, ".m3u8") || strings.Contains(lower, "/hls/") || strings.Contains(lower, ".mp4")
}

// extractHDFilmInlineStreams resolves current, dynamically ordered site player
// decoders before the older packed-JS and player-host fallbacks are attempted.
func extractHDFilmInlineStreams(html, iframeURL string, audioType AudioType, subtitles []Subtitle) []StreamSource {
	seen := make(map[string]bool)
	var sources []StreamSource
	for _, decoder := range parseHDFilmInlineDecoders(html) {
		decoded, ok := applyHDFilmDecodeSteps(decoder.parts, decoder.steps)
		if !ok || !validHDFilmVideoURL(decoded) {
			continue
		}
		decoded = strings.NewReplacer(`\/`, `/`, `\u0026`, `&`, `&amp;`, `&`).Replace(strings.TrimSpace(decoded))
		if seen[decoded] {
			continue
		}
		seen[decoded] = true

		lower := strings.ToLower(decoded)
		isHLS := strings.Contains(lower, ".m3u8") || strings.Contains(lower, "/hls/")
		format := "mp4"
		if isHLS {
			format = "hls"
		}
		quality := "1080p"
		if match := regexp.MustCompile(`(?i)(2160|1440|1080|720|540|480)p`).FindString(decoded); match != "" {
			quality = strings.ToLower(match)
		}
		title := "HDFilmCehennemi • " + quality
		if audioType == AudioTypeDub {
			title += " • [TR Dublaj]"
		} else if audioType == AudioTypeSub || audioType == AudioTypeOriginal {
			title += " • [TR Altyazı]"
		}
		sources = append(sources, StreamSource{
			Name:      "HDFilmCehennemi",
			Title:     title,
			URL:       decoded,
			Quality:   quality,
			Format:    format,
			IsHLS:     isHLS,
			AudioType: audioType,
			Headers: map[string]string{
				"Referer":    iframeURL,
				"User-Agent": "ExoPlayerLib/2.19.1",
			},
			Subtitles: subtitles,
		})
	}
	return sources
}
