package permlearn

import (
	"testing"
	"time"
)

func TestStoreLocalWriteProofShapes(t *testing.T) {
	for _, channel := range []string{"board", "terminal"} {
		t.Run(channel, func(t *testing.T) {
			store, key, question := setupPhoneRecord(t, "local-write-"+channel)
			question.AutoAllowRule = "Running Bash with exactly `go test` in project `/work/project` is allowed: the owner approved this exact action."
			question.SettingsPath = "/work/home/.claude/settings.json"
			question.SettingsIdentity = &AutoAllowFileIdentity{Exists: false}
			publishTestQuestion(t, store, key, question)
			decision := Decision{Key: key, Kind: KindWrite, AutoAllowRule: question.AutoAllowRule,
				At: question.PublishedAt.Add(time.Second), Proof: OwnerProof{
					Channel: channel, QuestionID: question.ID, QuestionDigest: question.Digest,
					OptionLabel: WriteDecisionLabel(),
				}}
			if err := store.Record(decision); err != nil {
				t.Fatal(err)
			}
			seen, ok, err := store.Seen(key)
			if err != nil || !ok || seen.Kind != KindWrite || seen.Proof.Channel != channel || seen.AutoAllowRule != question.AutoAllowRule {
				t.Fatalf("seen = %+v, %t, %v", seen, ok, err)
			}
			if err := store.Record(decision); err != nil {
				t.Fatalf("identical replay: %v", err)
			}
		})
	}
}
