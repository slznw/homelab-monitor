//go:build linux

package storage

import "testing"

func TestParseMD(t *testing.T) {
	const sample = `Personalities : [raid1] [raid5]
md0 : active raid1 sda1[0] sdb1[1]
      1046528 blocks super 1.2 [2/2] [UU]

md1 : active raid5 sdc1[0] sdd1[1] sde1[2]
      3145728 blocks super 1.2 level 5, 512k chunk, algorithm 2 [3/2] [UU_]
      [=>...................]  recovery =  7.9% (124800/1572864) finish=2.1min speed=11111K/sec

md2 : inactive sdf1[0](S)
      1046520 blocks super 1.2

unused devices: <none>
`
	arrs := parseMD(sample)
	if len(arrs) != 3 {
		t.Fatalf("got %d arrays, want 3: %+v", len(arrs), arrs)
	}

	a := arrs[0]
	if a.Name != "md0" || a.Level != "raid1" || a.Status != "ok" || a.Active != 2 || a.Total != 2 {
		t.Fatalf("md0: %+v", a)
	}

	b := arrs[1]
	if b.Name != "md1" || b.Level != "raid5" || b.Status != "degraded" || b.Active != 2 || b.Total != 3 {
		t.Fatalf("md1: %+v", b)
	}
	if b.Detail == "" {
		t.Fatalf("md1: recovery detail lost")
	}

	c := arrs[2]
	if c.Name != "md2" || c.Status != "inactive" {
		t.Fatalf("md2: %+v", c)
	}
}

func TestParseMDResyncHealthy(t *testing.T) {
	const sample = `md0 : active raid1 sda1[0] sdb1[1]
      1046528 blocks super 1.2 [2/2] [UU]
      [==>..................]  resync = 12.3% (128000/1046528) finish=1.0min speed=15000K/sec
`
	arrs := parseMD(sample)
	if len(arrs) != 1 || arrs[0].Status != "resyncing" {
		t.Fatalf("got %+v", arrs)
	}
}

func TestParseZPoolList(t *testing.T) {
	pools := parseZPoolList("rpool\tONLINE\t42%\ntank\tDEGRADED\t81%\n")
	if len(pools) != 2 {
		t.Fatalf("got %d pools: %+v", len(pools), pools)
	}
	if pools[0].Name != "rpool" || pools[0].Health != "ONLINE" || pools[0].Capacity != "42%" {
		t.Fatalf("rpool: %+v", pools[0])
	}
	if pools[1].Health != "DEGRADED" {
		t.Fatalf("tank: %+v", pools[1])
	}
}

func TestParseBtrfsShow(t *testing.T) {
	const sample = `Label: 'data'  uuid: 1234-5678
	Total devices 2 FS bytes used 1.00GiB
	devid    1 size 20.00GiB used 4.00GiB path /dev/sda1
	devid    2 size 20.00GiB used 500.00MiB path /dev/sdb1
Label: none  uuid: abcd-ef01
	Total devices 1 FS bytes used 100.00MiB
	devid    1 size 10.00GiB used 1.00GiB path /dev/sdc1
`
	fs := parseBtrfsShow(sample)
	if len(fs) != 2 {
		t.Fatalf("got %d filesystems: %+v", len(fs), fs)
	}
	if fs[0].Label != "data" || fs[0].UUID != "1234-5678" || fs[0].Devices != 2 {
		t.Fatalf("first: %+v", fs[0])
	}
	if fs[1].Label != "" || fs[1].UUID != "abcd-ef01" || fs[1].Devices != 1 {
		t.Fatalf("second: %+v", fs[1])
	}
}
