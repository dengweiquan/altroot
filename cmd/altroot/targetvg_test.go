package main

import (
	"reflect"
	"testing"
)

func TestClassifyTargetVGs(t *testing.T) {
	const tgt = "/dev/sdb"
	recs := []pvRec{
		{pv: "/dev/sdb3", vg: "oldclone", disk: tgt},         // fully contained
		{pv: "/dev/sdb1", vg: "oldclone", disk: tgt},         //
		{pv: "/dev/sdb2", vg: "spanner", disk: tgt},          // spanned
		{pv: "/dev/sdc1", vg: "spanner", disk: "/dev/sdc"},   //
		{pv: "/dev/sda3", vg: "source-vg", disk: "/dev/sda"}, // elsewhere only
		{pv: "/dev/sdb4", vg: "mystery", disk: tgt},          // spanned: one leg unresolvable
		{pv: "/dev/loop0", vg: "mystery", disk: ""},          //
		{pv: "/dev/sdd1", vg: "", disk: "/dev/sdd"},          // orphan PV, ignored
	}
	contained, spanned := classifyTargetVGs(recs, tgt)
	if !reflect.DeepEqual(contained, []string{"oldclone"}) {
		t.Errorf("contained = %v, want [oldclone]", contained)
	}
	if !reflect.DeepEqual(spanned, []string{"spanner", "mystery"}) {
		t.Errorf("spanned = %v, want [spanner mystery]", spanned)
	}
}

func TestClassifyTargetVGsEmpty(t *testing.T) {
	contained, spanned := classifyTargetVGs(nil, "/dev/sdb")
	if contained != nil || spanned != nil {
		t.Errorf("got %v / %v, want nil / nil", contained, spanned)
	}
}
