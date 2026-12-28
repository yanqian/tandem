package gitstore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBatchFramingAndIdentity(t *testing.T) {
	names := []string{"empty", "line"}
	ids := []string{digestBlob("blob", ""), digestBlob("blob", "x\n")}
	first := ids[0] + " blob 0\n\n"
	last := ids[1] + " blob 2\nx\n\n"
	ok := first + last
	got, index, err := decodeBlobs(names, ids, ok)
	if err != nil || len(got) != 2 || got["line"] != "x\n" || index != fmt.Sprintf("100644 %s 0\tempty\x00100644 %s 0\tline\x00", ids[0], ids[1]) {
		t.Fatal("batch round trip", err)
	}
	for _, bad := range []string{
		first, last + first, ok + "\n", ok[:len(ok)-1], first + first,
		strings.Replace(ok, "x\n", "y\n", 1),
		strings.Replace(ok, "blob 2", "tree 2", 1),
		strings.Replace(ok, "blob 2", "blob 02", 1),
		strings.Replace(ok, "blob 2", "blob -1", 1),
		strings.Replace(ok, ids[0]+" blob ", "", 1),
	} {
		if _, _, err := decodeBlobs(names, ids, bad); err == nil {
			t.Fatal("invalid batch accepted")
		}
	}
}

func TestFlatBatchPayloadLimit(t *testing.T) {
	r := Repo{Dir: t.TempDir()}
	command(t, r, "init", "-q")
	for _, extra := range []int{0, 1} {
		for name, value := range map[string]string{"go.mod": "module x\n", "a": strings.Repeat("z", maxBytes-len("module x\n")+extra), "b": ""} {
			if err := os.WriteFile(filepath.Join(r.Dir, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		command(t, r, "add", ".")
		command(t, r, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-qm", "boundary")
		head := command(t, r, "rev-parse", "HEAD")
		files, err := r.Files(context.Background(), head)
		if (err == nil) != (extra == 0) || extra == 0 && len(files) != 3 {
			t.Fatal(extra, err)
		}
	}
}
