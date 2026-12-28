package main

import (
	"bytes"
	"os"
	"testing"
)

func TestM8FrozenRoster(t *testing.T) {
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir("../.."); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(dir); err != nil {
			t.Fatal(err)
		}
	})
	b, err := roster(registration, "M8")
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range b.Tasks {
		if _, err := roster(registration, job.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, from := range []string{b.Tasks[0].Contract, b.Tasks[0].ID, b.Model, b.Tree} {
		tampered := bytes.Replace(registration, []byte(from), []byte("D14"), 1)
		if _, err := roster(tampered, "M8"); err == nil {
			t.Fatal("accepted altered registration", from)
		}
	}
	if _, err := roster(registration, "D23"); err == nil {
		t.Fatal("unregistered task")
	}
}
