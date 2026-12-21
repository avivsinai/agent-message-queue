package buzzevent

import (
	"errors"
	"testing"

	"fiatjaf.com/nostr"
)

func TestVerifySignedNIP01ChannelMessage(t *testing.T) {
	src := nostr.Event{
		Kind:      KindChannelMessage,
		CreatedAt: 1_800_000_000,
		Tags:      nostr.Tags{{"h", "chan-1"}, {"e", "deadbeef"}},
		Content:   "allow <req> & \"quote\" \\slash\nline2\t✓",
	}
	if err := src.Sign(nostr.SecretKey{7}); err != nil {
		t.Fatal(err)
	}
	raw, err := src.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	evt, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if err := Verify(evt, "chan-1"); err != nil {
		t.Fatalf("Verify() error = %v, want nil", err)
	}
	if err := Verify(evt, "other-chan"); !errors.Is(err, ErrWrongChannel) {
		t.Fatalf("Verify(other channel) = %v, want ErrWrongChannel", err)
	}
	badSig := evt
	badSig.Sig = "00" + badSig.Sig[2:]
	if err := Verify(badSig, "chan-1"); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("Verify(bad sig) = %v, want ErrBadSignature", err)
	}
	badID := evt
	badID.Content += "!"
	if err := Verify(badID, "chan-1"); !errors.Is(err, ErrWrongID) {
		t.Fatalf("Verify(bad content) = %v, want ErrWrongID", err)
	}
}
