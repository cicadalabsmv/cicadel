package mail

import (
	"context"
	"testing"
)

func TestCapture(t *testing.T) {
	c := &Capture{}
	s := Sender{c}
	m := Message{From: "sender@example.com", To: []string{"to@example.com"}, Subject: "Hello", Text: "Body"}
	if e := s.Send(context.Background(), m); e != nil {
		t.Fatal(e)
	}
	m.To[0] = "changed@example.com"
	if c.Messages()[0].To[0] != "to@example.com" {
		t.Fatal("mutable capture")
	}
	m.Subject = "Hello\r\nBcc: attacker@example.com"
	if e := s.Send(context.Background(), m); e == nil {
		t.Fatal("header injection accepted")
	}
}
