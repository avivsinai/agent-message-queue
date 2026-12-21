package buzzevent

import (
	"errors"
	"strings"
	"testing"
)

// Vectors generated once with the pinned fiatjaf.com/nostr library (PR #2826 r1
// parity findings) so this test verifies exact serialization and parser parity
// without importing the library.
const (
	goldenRaw = `{"kind":9,"id":"d7b9461453e294f1c3f550de2296da7de4806e172b60af80997f5b23de6f963a","pubkey":"308138e71be25e092fdc9da03d5357421bc7280356a1381a6186d63a0ca8dd7f","created_at":1800000000,"tags":[["h","chan-1"],["e","deadbeef"]],"content":"allow <req> & \"quote\" \\slash\nline2\t✓","sig":"93bdad4c04075f4b0fca94bbb061500cc91abf4b9778506599656a9a096e2cc0cc4fe4b6c30eb8ed503a4bd8da29cfab74a3bedb233f1440601346d4f28e6c52"}`
	goldenID  = "d7b9461453e294f1c3f550de2296da7de4806e172b60af80997f5b23de6f963a"

	ctl01Raw        = `{"kind":9,"id":"f227135e6c797ee497147df3a1a6c67aa7bc31b077adb4e0c4ad2f92e7a41a18","pubkey":"308138e71be25e092fdc9da03d5357421bc7280356a1381a6186d63a0ca8dd7f","created_at":1800000000,"tags":[["h","chan-1"]],"content":"a\u0001b","sig":"cde4f585c0822912de21736012caa6b834af76fbebe9cf694d4c29e4b769cd677694f3db8dd320d9088c8ed95ffd614a01a28474f1c26aa987cc74c4e30ba32e"}`
	ctlBackspaceRaw = `{"kind":9,"id":"eb46ee21725da3841bd52088619710cf154f160e2c153fb03921ef3a512383ec","pubkey":"308138e71be25e092fdc9da03d5357421bc7280356a1381a6186d63a0ca8dd7f","created_at":1800000000,"tags":[["h","chan-1"]],"content":"a\u0008b","sig":"4d042f14cce6273ccc80c109e3152fd949228d2edcf38f5093b867ad113fc102d1a3c1defbdc1d54449b6e48504ea82085a9527628a4869921a5ddadfbfe4d8c"}`
	ctlFormfeedRaw  = `{"kind":9,"id":"994b05179983ae0664083e3f349cb25e294aaf8f2968e6e079250a7a8aa2182d","pubkey":"308138e71be25e092fdc9da03d5357421bc7280356a1381a6186d63a0ca8dd7f","created_at":1800000000,"tags":[["h","chan-1"]],"content":"a\u000cb","sig":"9a9aa328906770d54de756a7da1b2f4ebbffbf6f648ff39eec9b16de19559704088fcec86f189921c768b5c53248c50076558df04634aa8bb336eed9f8d2e523"}`
	lineSepHTMLRaw  = `{"kind":9,"id":"354b1c359747f564aee32c0f47c9141a4e76f22ca277e47fec63b11d696632c6","pubkey":"308138e71be25e092fdc9da03d5357421bc7280356a1381a6186d63a0ca8dd7f","created_at":1800000000,"tags":[["h","chan-1"]],"content":"\u2028<>&","sig":"9a3a30fa76a2e2b8ed99abcecf42869321a4391698e3c7fb8f3e6848b3951905706c254dd52557aa291c07449ec9021c59aca24c19c2910943247c15b21d396b"}`
	tagCtlRaw       = `{"kind":9,"id":"000be1647da07c33ceb68e3f217cd282c572cb50539c8cc255b9ec1bfc175391","pubkey":"308138e71be25e092fdc9da03d5357421bc7280356a1381a6186d63a0ca8dd7f","created_at":1800000000,"tags":[["h","chan-1"],["t","a\u000cb"]],"content":"ok","sig":"ad6798bae4982cf1496726bfccead82f9c04e3d0c62526dd27772f0545531bb1cb4f72ddf30fcbb70090885a10d28e5d10fdbb081a7844a0b590ce9bdee381fe"}`
	emptyTagRaw     = `{"kind":9,"id":"c97a7fdb4cdfb0b91a98f5d9531d593595fb888572283fe644c8d80e975ddb29","pubkey":"308138e71be25e092fdc9da03d5357421bc7280356a1381a6186d63a0ca8dd7f","created_at":1800000000,"tags":[["h","chan-1"],[]],"content":"yes","sig":"7b8c724e21d1c91567af731ef04886e2d3568e6b2a66f8ad5ba597cf432a69a89c514dcaf4a8a789ef29556f03465de2c2e3130b2bb63f659f39c76a241e9fa5"}`
	emptyTagItemRaw = `{"kind":9,"id":"6fd3e2819a6051d791485ecd27c36d167ed25c9ee7be3ff214fe4e48d0a5b558","pubkey":"308138e71be25e092fdc9da03d5357421bc7280356a1381a6186d63a0ca8dd7f","created_at":1800000000,"tags":[["h","chan-1"],["e",""]],"content":"yes","sig":"5bbfa09d106acbb72263886f0ce4b15d6a84eda0b970289b933ecb596995d3bde85512dadceb9dfe036fbbae915db8298b7017575a3a07e6aba51f49b29dd2b2"}`
	fffdRaw         = `{"kind":9,"id":"ec47d89bcd10be7005af1318013af3e7b7baddbe9fe02b8e431835f989178a16","pubkey":"308138e71be25e092fdc9da03d5357421bc7280356a1381a6186d63a0ca8dd7f","created_at":1800000000,"tags":[["h","chan-1"]],"content":"yes ` + "\uFFFD" + `","sig":"d6ce822959f0e18ab956e2208891b45130316cdb196fdd8ef9972fe44b33dd209cf8d09c4066f03bfc5ff9fa112e71987920d6db84d87dee65775c178c791a28"}`
)

func TestVerifySignedChannelMessage(t *testing.T) {
	// Golden vector + library-signed control-byte and Unicode parity rows (PR #2826 r1 finding 1 & 2).
	for _, tc := range []struct {
		name   string
		raw    string
		wantID string
	}{
		{name: "golden", raw: goldenRaw, wantID: goldenID},
		{name: "control byte 0x01", raw: ctl01Raw},
		{name: "control backspace", raw: ctlBackspaceRaw},
		{name: "control formfeed", raw: ctlFormfeedRaw},
		{name: "line separator and html", raw: lineSepHTMLRaw},
		{name: "tag item control byte", raw: tagCtlRaw},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evt, err := Parse([]byte(tc.raw))
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if tc.wantID != "" && evt.ID != tc.wantID {
				t.Fatalf("evt.ID = %q, want %q", evt.ID, tc.wantID)
			}
			if err := Verify(evt, "chan-1"); err != nil {
				t.Fatalf("Verify() error = %v, want nil", err)
			}
		})
	}

	golden, err := Parse([]byte(goldenRaw))
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(golden, "other-chan"); !errors.Is(err, ErrWrongChannel) {
		t.Fatalf("Verify(other channel) = %v, want ErrWrongChannel", err)
	}
	badSig := golden
	badSig.Sig = "00" + badSig.Sig[2:]
	if err := Verify(badSig, "chan-1"); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("Verify(bad sig) = %v, want ErrBadSignature", err)
	}
	badID := golden
	badID.Content += "!"
	if err := Verify(badID, "chan-1"); !errors.Is(err, ErrWrongID) {
		t.Fatalf("Verify(bad content) = %v, want ErrWrongID", err)
	}

	// Parser parity refusals (PR #2826 r1 finding 3).
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{name: "case-variant key CONTENT", raw: []byte(strings.Replace(goldenRaw, `"content":`, `"CONTENT":`, 1))},
		{name: "case-variant key Kind", raw: []byte(strings.Replace(goldenRaw, `"kind":`, `"Kind":`, 1))},
		{name: "escaped key name", raw: []byte(strings.Replace(goldenRaw, `"id":`, `"\u0069d":`, 1))},
		{name: "extra unknown key", raw: []byte(strings.TrimSuffix(goldenRaw, "}") + `,"extra":1}`)},
		{name: "duplicate key", raw: []byte(strings.TrimSuffix(goldenRaw, "}") + `,"kind":9}`)},
		{name: "null tag", raw: []byte(strings.Replace(emptyTagRaw, `[["h","chan-1"],[]]`, `[["h","chan-1"],null]`, 1))},
		{name: "null tag item", raw: []byte(strings.Replace(emptyTagItemRaw, `["e",""]`, `["e",null]`, 1))},
		{name: "invalid UTF-8 bytes", raw: []byte(strings.Replace(fffdRaw, "yes \uFFFD", "yes \xff", 1))},
	} {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			if _, err := Parse(tc.raw); err == nil {
				t.Fatalf("Parse(%s) succeeded, want error", tc.name)
			}
		})
	}
}
