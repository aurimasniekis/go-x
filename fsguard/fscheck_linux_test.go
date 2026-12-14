//go:build linux

package fsguard

import "testing"

func TestLinuxNames(t *testing.T) {
	t.Parallel()
	tests := []struct {
		magic int64
		want  string
	}{
		{0x6969, "nfs"},
		{0x517B, "smb"},
		{0xFF534D42, "cifs"},
		{0xFE534D42, "smb2"},
		{0x65735546, "fuse"},
		{0x01021997, "9p"},
		{0x00C36400, "ceph"},
		{0x5346414F, "afs"},
		{0x73757245, "coda"},
		{0x01161970, "gfs2"},
		{0x7461636F, "ocfs2"},
		{0x47504653, "gpfs"},
		{0x013111A8, "ibrix"},
		{0x6B414653, "kafs"},
		{0x0BD00BD0, "lustre"}, //nolint:misspell // Lustre is a filesystem name
		{0xEF53, ""},           // ext4
		{0x9123683E, ""},       // btrfs
	}
	for _, tt := range tests {
		got := linuxName(tt.magic)
		if got != tt.want {
			t.Errorf("linuxName(%#x) = %q, want %q", tt.magic, got, tt.want)
		}
		if (tt.want != "") != isNetworkFS(got) {
			t.Errorf("isNetworkFS(%q) disagrees", got)
		}
	}
}

const fsTypeDetects = true
