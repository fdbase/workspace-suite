package meetings

import (
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	// Env32V1Prefix is the canonical cross-repo prefix for 32-bin audio energy envelope fingerprints.
	Env32V1Prefix = "env32:v1:"
	// Env32V1Bins is the fixed number of energy envelope buckets.
	Env32V1Bins = 32
	// Env32V1Zero is the canonical zero-energy fingerprint string.
	Env32V1Zero = "env32:v1:0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0"
)

// ComputeEnv32V1 computes the canonical 32-bin audio energy envelope fingerprint from mono float32 samples.
// Algorithm is bit-for-bit aligned across Go (fdbase / workspace-meetings / ext-webhook-ingest),
// Swift (fdbase-ios), and Kotlin (fdbase-android).
func ComputeEnv32V1(samples []float32) string {
	n := len(samples)
	if n == 0 {
		return Env32V1Zero
	}
	f64 := make([]float64, n)
	for i, s := range samples {
		v := float64(s)
		if math.IsNaN(v) || math.IsInf(v, 0) {
			v = 0
		}
		f64[i] = v
	}
	return ComputeEnv32V1Float64(f64)
}

// ComputeEnv32V1Float64 computes the canonical 32-bin audio energy envelope fingerprint from mono float64 samples.
func ComputeEnv32V1Float64(samples []float64) string {
	n := len(samples)
	if n == 0 {
		return Env32V1Zero
	}

	var rms [Env32V1Bins]float64
	maxRMS := 0.0
	for i := 0; i < Env32V1Bins; i++ {
		start := (i * n) / Env32V1Bins
		end := ((i + 1) * n) / Env32V1Bins
		var val float64
		if end <= start {
			idx := start
			if idx >= n {
				idx = n - 1
			}
			v := samples[idx]
			if math.IsNaN(v) || math.IsInf(v, 0) {
				v = 0
			}
			val = math.Abs(v)
		} else {
			sumSq := 0.0
			for j := start; j < end; j++ {
				v := samples[j]
				if math.IsNaN(v) || math.IsInf(v, 0) {
					v = 0
				}
				sumSq += v * v
			}
			val = math.Sqrt(sumSq / float64(end-start))
		}
		rms[i] = val
		if val > maxRMS {
			maxRMS = val
		}
	}

	if maxRMS <= 0.0 || math.IsNaN(maxRMS) || math.IsInf(maxRMS, 0) {
		return Env32V1Zero
	}

	var bins [Env32V1Bins]uint8
	for i := 0; i < Env32V1Bins; i++ {
		q := int(math.Floor((rms[i]/maxRMS)*255.0 + 0.5))
		if q < 0 {
			q = 0
		} else if q > 255 {
			q = 255
		}
		bins[i] = uint8(q)
	}
	return FormatEnv32V1(bins)
}

// ComputeEnv32V1FromPCM16LE converts raw interleaved little-endian 16-bit signed PCM into mono float64
// (normalized by 32768.0 and averaged across channels) and computes its env32:v1 fingerprint.
func ComputeEnv32V1FromPCM16LE(pcm []byte, channels int) string {
	if channels < 1 {
		channels = 1
	}
	frameBytes := channels * 2
	frames := len(pcm) / frameBytes
	if frames == 0 {
		return Env32V1Zero
	}
	mono := make([]float64, frames)
	invCh := 1.0 / float64(channels)
	for f := 0; f < frames; f++ {
		base := f * frameBytes
		sum := 0.0
		for c := 0; c < channels; c++ {
			off := base + c*2
			s := int16(binary.LittleEndian.Uint16(pcm[off : off+2]))
			sum += float64(s) / 32768.0
		}
		mono[f] = sum * invCh
	}
	return ComputeEnv32V1Float64(mono)
}

// FormatEnv32V1 formats 32 quantized bins into the canonical `env32:v1:<b0>,...,<b31>` string.
func FormatEnv32V1(bins [Env32V1Bins]uint8) string {
	var sb strings.Builder
	sb.Grow(len(Env32V1Prefix) + Env32V1Bins*4)
	sb.WriteString(Env32V1Prefix)
	for i := 0; i < Env32V1Bins; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.Itoa(int(bins[i])))
	}
	return sb.String()
}

// ParseEnv32V1 strictly parses and validates an `env32:v1:<32 ints 0..255>` fingerprint string.
func ParseEnv32V1(raw string) ([Env32V1Bins]uint8, error) {
	var out [Env32V1Bins]uint8
	if !strings.HasPrefix(raw, Env32V1Prefix) {
		return out, fmt.Errorf("%w: audio_fingerprint must start with %q", ErrInvalidInput, Env32V1Prefix)
	}
	body := raw[len(Env32V1Prefix):]
	parts := strings.Split(body, ",")
	if len(parts) != Env32V1Bins {
		return out, fmt.Errorf("%w: audio_fingerprint must have %d comma-separated bins, got %d", ErrInvalidInput, Env32V1Bins, len(parts))
	}
	for i, p := range parts {
		if len(p) == 0 || len(p) > 3 {
			return out, fmt.Errorf("%w: invalid env32:v1 bin[%d] %q", ErrInvalidInput, i, p)
		}
		for j := 0; j < len(p); j++ {
			if p[j] < '0' || p[j] > '9' {
				return out, fmt.Errorf("%w: invalid env32:v1 bin[%d] %q", ErrInvalidInput, i, p)
			}
		}
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 || v > 255 {
			return out, fmt.Errorf("%w: env32:v1 bin[%d] out of range 0..255: %q", ErrInvalidInput, i, p)
		}
		out[i] = uint8(v)
	}
	return out, nil
}

// ValidateEnv32V1 validates that raw conforms strictly to `env32:v1:<32 ints 0..255>`.
func ValidateEnv32V1(raw string) error {
	_, err := ParseEnv32V1(raw)
	return err
}

// Env32V1CosineSimilarity computes the cosine similarity in [0.0, 1.0] between two valid env32:v1 fingerprints.
// If either fingerprint is all zeros, cosine similarity is 0.0.
func Env32V1CosineSimilarity(a, b string) (float64, error) {
	va, err := ParseEnv32V1(a)
	if err != nil {
		return 0, err
	}
	vb, err := ParseEnv32V1(b)
	if err != nil {
		return 0, err
	}
	var dot, normA, normB float64
	for i := 0; i < Env32V1Bins; i++ {
		fa := float64(va[i])
		fb := float64(vb[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA <= 0 || normB <= 0 {
		return 0, nil
	}
	sim := dot / (math.Sqrt(normA) * math.Sqrt(normB))
	if sim < 0 {
		return 0, nil
	}
	if sim > 1 {
		return 1, nil
	}
	return sim, nil
}

// CombineEnv32V1Fingerprints aggregates multiple ordered segment env32:v1 fingerprints into
// one representative session-level env32:v1 fingerprint using RMS across segments.
// Returns "" when no valid non-empty fingerprints are provided.
func CombineEnv32V1Fingerprints(fps []string) string {
	var parsed [][Env32V1Bins]uint8
	for _, raw := range fps {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if bins, err := ParseEnv32V1(raw); err == nil {
			parsed = append(parsed, bins)
		}
	}
	if len(parsed) == 0 {
		return ""
	}
	if len(parsed) == 1 {
		return FormatEnv32V1(parsed[0])
	}
	var rms [Env32V1Bins]float64
	maxRMS := 0.0
	for i := 0; i < Env32V1Bins; i++ {
		sumSq := 0.0
		for _, p := range parsed {
			v := float64(p[i])
			sumSq += v * v
		}
		val := math.Sqrt(sumSq / float64(len(parsed)))
		rms[i] = val
		if val > maxRMS {
			maxRMS = val
		}
	}
	if maxRMS <= 0 {
		return Env32V1Zero
	}
	var out [Env32V1Bins]uint8
	for i := 0; i < Env32V1Bins; i++ {
		q := int(math.Floor((rms[i]/maxRMS)*255.0 + 0.5))
		if q < 0 {
			q = 0
		} else if q > 255 {
			q = 255
		}
		out[i] = uint8(q)
	}
	return FormatEnv32V1(out)
}
