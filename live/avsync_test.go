package live

import "testing"

func makeTestTSPacket(pid uint16, streamID byte, ptsSeconds float64) []byte {
	pkt := make([]byte, 188)
	pkt[0] = 0x47
	pkt[1] = 0x40 | byte((pid>>8)&0x1F)
	pkt[2] = byte(pid & 0xFF)
	pkt[3] = 0x10 // payload only

	// PES header
	pkt[4] = 0x00
	pkt[5] = 0x00
	pkt[6] = 0x01
	pkt[7] = streamID
	pkt[8] = 0x00
	pkt[9] = 0x00
	pkt[10] = 0x80
	pkt[11] = 0x80 // PTS present
	pkt[12] = 0x05 // header data length

	pts := uint64(ptsSeconds * 90000.0)
	pkt[13] = 0x21 | byte((pts>>29)&0x0E)
	pkt[14] = byte((pts >> 22) & 0xFF)
	pkt[15] = 0x01 | byte((pts>>14)&0xFE)
	pkt[16] = byte((pts >> 7) & 0xFF)
	pkt[17] = 0x01 | byte((pts<<1)&0xFE)
	return pkt
}

func TestCheckMPEGTSAVSync(t *testing.T) {
	// 1. Synced stream (0.10s skew) -> ok
	var synced []byte
	for i := 0; i < 4; i++ {
		synced = append(synced, makeTestTSPacket(0x100, 0xE0, 100.10)...)
		synced = append(synced, makeTestTSPacket(0x101, 0xC0, 100.00)...)
	}
	if diff, bad := checkMPEGTSAVSync(synced); bad {
		t.Fatalf("expected synced stream to pass, got skew=%.2fs", diff)
	}

	// 2. Desynced stream (8.35s skew like Kool S1) -> demoted
	var desynced []byte
	for i := 0; i < 4; i++ {
		desynced = append(desynced, makeTestTSPacket(0x100, 0xE0, 13627.73)...)
		desynced = append(desynced, makeTestTSPacket(0x101, 0xC0, 13619.38)...)
	}
	if diff, bad := checkMPEGTSAVSync(desynced); !bad || diff < 8.0 {
		t.Fatalf("expected desynced stream to be flagged, got bad=%v skew=%.2fs", bad, diff)
	}
}
