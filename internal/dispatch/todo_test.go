package dispatch

import "testing"

func TestTodoLabelsValidItemAndRefusesInvalidItem(t *testing.T) {
	for _, test := range []struct {
		name      string
		item      string
		wantLabel string
		wantErr   bool
	}{
		{name: "valid", item: "équipe/提案", wantLabel: "task:équipe/提案"},
		{name: "empty", item: "", wantErr: true},
		{name: "whitespace", item: "bad item", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			sent := false
			var message Message
			o := operation{
				Request: Request{Item: test.item, To: "seat", Body: "Build the parser."},
				Services: Services{Send: func(_ string, m Message) (string, error) {
					sent, message = true, m
					return "message-one", nil
				}},
				Result: &Result{Thread: "work/test"},
			}
			err := o.todo("")
			if test.wantErr {
				if err == nil {
					t.Fatalf("invalid item %q was accepted", test.item)
				}
				if sent {
					t.Fatalf("invalid item %q sent a dispatch", test.item)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !sent || message.Label != test.wantLabel {
				t.Fatalf("dispatch label = %q, sent = %v", message.Label, sent)
			}
		})
	}
}
