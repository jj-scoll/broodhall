package main

import "testing"

// T01: writes into /etc and onto a disk by a command, not only by a shell redirect.
func TestEtcAndDiskWrites(t *testing.T) {
	const (
		etc  = "ask:etc-write"
		disk = "ask:disk-write"
	)
	for cmd, want := range map[string]string{
		"echo x | sudo tee -a /etc/hosts":              etc,
		"tee /tmp/a /etc/profile < x":                  etc,
		"sudo cp x /etc/cron.d/job":                    etc,
		"cp -t /etc/sudoers.d x":                       etc,
		"cp --target-directory=/etc x y":               etc,
		"sudo mv x /etc/":                              etc,
		"sudo install -m 644 x /etc/udev/rules.d/x":    etc,
		"install -d /etc/foo":                          etc,
		"cp x /tmp/../etc/hosts":                       etc,
		"sed -i 's/a/b/' /etc/hosts":                   etc,
		"sudo sed -i.bak -e 's/a/b/' /etc/fstab":       etc,
		"sed --in-place -E 's/a/b/' /etc/fstab":        etc,
		"sudo mkfs.ext4 /dev/sda1":                     disk,
		"mkfs -t ext4 -F /dev/nvme0n1p2":               disk,
		"sudo wipefs -a /dev/sda":                      disk,
		"wipefs --all --force /dev/disk/by-id/ata-x":   disk,
		"cat disk.img > /dev/sda":                      disk,
		"zcat i.gz | sudo tee /dev/mmcblk0 >/dev/null": disk,
		"sudo cp image.iso /dev/sdb":                   disk,

		"cp -t/etc a":                                   etc,
		"cp -at /etc a":                                 etc,
		"cp x /etc/x -S .bak":                           etc,
		"install x /etc/x -m 644":                       etc,
		"cd /etc && sudo cp /tmp/x hosts":               etc,
		"cd /etc/apt; tee sources.list < x":             etc,
		"cp -S .bak x y":                                "allow",
		"cp -t/tmp /etc/hosts":                          "allow",
		"install -m 644 -o root /etc/os-release /tmp/o": "allow",
		"cd /etc && cat hosts":                          "allow",
		"cd /etc && cp hosts /tmp/h":                    "allow",
		"cd /etc; cd /tmp; cp a b":                      "allow",
		"cd /etc && cd - && cp a b":                     "allow",

		"cat /etc/hosts":                        "allow",
		"cp /etc/hosts /tmp/hosts":              "allow",
		"cp /etc/hosts .":                       "allow",
		"mv notes.md etc/notes.md":              "allow",
		"cp x /etcetera/y":                      "allow",
		"tee /tmp/etc.log < x":                  "allow",
		"install -m 644 /etc/os-release /tmp/o": "allow",
		"sed 's/a/b/' /etc/hosts":               "allow",
		"sed -n '/etc/p' notes.md":              "allow",
		"sed -i '/etc/d' notes.md":              "allow",
		"sed -i -e 's,x,/etc/y,' conf":          "allow",
		"echo x > /dev/null":                    "allow",
		"echo x >/dev/stderr":                   "allow",
		"echo x > /dev/tty":                     "allow",
		"echo x > /dev/shm/f":                   "allow",
		"tee /dev/stderr < x":                   "allow",
		"cp x /dev/null":                        "allow",
		"mkfs.ext4 disk.img":                    "allow",
		"mkfs.vfat -C /tmp/esp.img 65536":       "allow",
		"wipefs /dev/sda":                       "allow",
		"wipefs -n -a /dev/sda":                 "allow",
		"wipefs -a disk.img":                    "allow",
		"lsblk /dev/sda":                        "allow",
		"echo 'sudo tee /etc/hosts'":            "allow",
		"git commit -m 'cp x /etc/hosts'":       "allow",
	} {
		env := &guardEnv{Cwd: t.TempDir(), Home: "/home/u", State: memState{}}
		if got := decide(env, cmd).Kind(); got != want {
			t.Errorf("%q = %s, want %s", cmd, got, want)
		}
	}
}

// T09: a squash merge body becomes a commit on main with no local push to check.
func TestSessionURLGhPrMerge(t *testing.T) {
	for cmd, want := range map[string]int{
		"gh pr merge 3 --squash --body '" + fakeSessionURL + "'": 2,
		"gh pr merge --squash -t 'x " + fakeSessionURL + "'":     2,
		"gh -R o/r pr merge 3 -b " + fakeSessionURL:              2,
		"gh pr merge 3 --squash --body 'clean'":                  0,
		"gh pr view 3 --json body | grep " + fakeSessionURL:      0,
	} {
		if got := sessionURLRule(sessEnv(nil), cmd).Exit; got != want {
			t.Errorf("%q: exit %d, want %d", cmd, got, want)
		}
	}
}
