package meetings

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

const (
	// DefaultMaxASRChunkBytes stays safely below the 25 MiB OpenAI Whisper multipart cap.
	DefaultMaxASRChunkBytes = 20 << 20 // 20 MiB
	wavHeaderBytes          = 44
)

// WAVChunk represents one valid RIFF/WAVE PCM chunk sliced from a larger WAV recording.
type WAVChunk struct {
	Index      int
	OffsetMS   int64
	DurationMS int64
	Data       []byte
}

type wavInfo struct {
	audioFormat   uint16
	numChannels   uint16
	sampleRate    uint32
	byteRate      uint32
	blockAlign    uint16
	bitsPerSample uint16
	dataOffset    int
	dataSize      int
}

func parseWAVInfo(raw []byte) (wavInfo, bool) {
	if len(raw) < wavHeaderBytes {
		return wavInfo{}, false
	}
	if string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		return wavInfo{}, false
	}

	var info wavInfo
	var hasFmt, hasData bool
	pos := 12
	for pos+8 <= len(raw) {
		chunkID := string(raw[pos : pos+4])
		chunkSize := int(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		payloadStart := pos + 8
		if chunkSize < 0 || payloadStart > len(raw) {
			break
		}
		payloadEnd := payloadStart + chunkSize
		if payloadEnd > len(raw) {
			payloadEnd = len(raw)
		}

		switch chunkID {
		case "fmt ":
			if payloadEnd-payloadStart >= 16 {
				info.audioFormat = binary.LittleEndian.Uint16(raw[payloadStart : payloadStart+2])
				info.numChannels = binary.LittleEndian.Uint16(raw[payloadStart+2 : payloadStart+4])
				info.sampleRate = binary.LittleEndian.Uint32(raw[payloadStart+4 : payloadStart+8])
				info.byteRate = binary.LittleEndian.Uint32(raw[payloadStart+8 : payloadStart+12])
				info.blockAlign = binary.LittleEndian.Uint16(raw[payloadStart+12 : payloadStart+14])
				info.bitsPerSample = binary.LittleEndian.Uint16(raw[payloadStart+14 : payloadStart+16])
				hasFmt = true
			}
		case "data":
			info.dataOffset = payloadStart
			info.dataSize = payloadEnd - payloadStart
			hasData = true
		}

		if hasFmt && hasData {
			break
		}
		advance := chunkSize
		if advance%2 == 1 {
			advance++ // RIFF chunks are word-aligned
		}
		pos = payloadStart + advance
	}

	if !hasFmt || !hasData || info.sampleRate == 0 || info.numChannels == 0 || info.bitsPerSample == 0 {
		return wavInfo{}, false
	}
	if info.blockAlign == 0 {
		info.blockAlign = info.numChannels * (info.bitsPerSample / 8)
	}
	if info.byteRate == 0 {
		info.byteRate = info.sampleRate * uint32(info.blockAlign)
	}
	if info.blockAlign == 0 || info.byteRate == 0 {
		return wavInfo{}, false
	}
	return info, true
}

// IsWAVPayload reports whether raw begins with a valid RIFF/WAVE header.
func IsWAVPayload(raw []byte) bool {
	_, ok := parseWAVInfo(raw)
	return ok
}

// ProbeWAVDurationMS returns the exact duration in milliseconds for PCM/IEEE-float WAV data,
// or 0 if raw is not a valid WAV payload.
func ProbeWAVDurationMS(raw []byte) int64 {
	info, ok := parseWAVInfo(raw)
	if !ok || info.byteRate == 0 || info.dataSize <= 0 {
		return 0
	}
	return int64(info.dataSize) * 1000 / int64(info.byteRate)
}

// SplitWAVIfNeeded splits a PCM/IEEE-float RIFF/WAVE payload into frame-aligned valid WAV chunks
// when len(raw) exceeds maxChunkBytes. Returns (chunks, didSplit, err).
// For non-WAV payloads, returns (nil, false, nil) so callers can decide whether to send directly or reject.
func SplitWAVIfNeeded(raw []byte, maxChunkBytes int) ([]WAVChunk, bool, error) {
	if maxChunkBytes <= wavHeaderBytes+1024 {
		maxChunkBytes = DefaultMaxASRChunkBytes
	}
	info, ok := parseWAVInfo(raw)
	if !ok {
		return nil, false, nil
	}
	if len(raw) <= maxChunkBytes {
		return []WAVChunk{
			{
				Index:      0,
				OffsetMS:   0,
				DurationMS: ProbeWAVDurationMS(raw),
				Data:       raw,
			},
		}, false, nil
	}
	// Only PCM (1) and IEEE float (3) can be losslessly sliced by frame boundary without codec re-encoding.
	if info.audioFormat != 1 && info.audioFormat != 3 {
		return nil, false, fmt.Errorf("%w: compressed WAV format (%d) exceeds %d bytes and cannot be split without transcoding", ErrInvalidInput, info.audioFormat, maxChunkBytes)
	}

	maxPayload := maxChunkBytes - wavHeaderBytes
	align := int(info.blockAlign)
	if align <= 0 {
		align = 2
	}
	maxPayload = (maxPayload / align) * align
	if maxPayload <= 0 {
		return nil, false, fmt.Errorf("%w: maxChunkBytes too small for WAV blockAlign=%d", ErrInvalidInput, align)
	}

	pcm := raw[info.dataOffset : info.dataOffset+info.dataSize]
	chunks := make([]WAVChunk, 0, (len(pcm)+maxPayload-1)/maxPayload)
	for offset, idx := 0, 0; offset < len(pcm); idx++ {
		end := offset + maxPayload
		if end > len(pcm) {
			end = len(pcm)
		}
		sliceLen := ((end - offset) / align) * align
		if sliceLen <= 0 {
			break
		}
		slice := pcm[offset : offset+sliceLen]
		wavBytes := encodeWAVChunk(info, slice)
		offsetMS := int64(offset) * 1000 / int64(info.byteRate)
		durMS := int64(sliceLen) * 1000 / int64(info.byteRate)
		chunks = append(chunks, WAVChunk{
			Index:      idx,
			OffsetMS:   offsetMS,
			DurationMS: durMS,
			Data:       wavBytes,
		})
		offset += sliceLen
	}
	if len(chunks) == 0 {
		return nil, false, fmt.Errorf("%w: WAV audio contains no PCM samples", ErrInvalidInput)
	}
	return chunks, true, nil
}

func encodeWAVChunk(info wavInfo, pcm []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(wavHeaderBytes + len(pcm))
	dataLen := uint32(len(pcm))
	riffLen := uint32(36) + dataLen

	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, riffLen)
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, info.audioFormat)
	_ = binary.Write(&buf, binary.LittleEndian, info.numChannels)
	_ = binary.Write(&buf, binary.LittleEndian, info.sampleRate)
	_ = binary.Write(&buf, binary.LittleEndian, info.byteRate)
	_ = binary.Write(&buf, binary.LittleEndian, info.blockAlign)
	_ = binary.Write(&buf, binary.LittleEndian, info.bitsPerSample)
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, dataLen)
	buf.Write(pcm)
	return buf.Bytes()
}
