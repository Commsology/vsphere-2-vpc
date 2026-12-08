package worker

import "testing"

// kernelOf runs bm-check.sh on an Ubuntu-like guest with the two kernels of ubuntuFiles (6.8.0-100 and 6.8.0-139, both
// with a /boot/vmlinuz) plus files, and returns the kernel it says boots by default.
func kernelOf(t *testing.T, files map[string]string) string {
	t.Helper()
	all := ubuntuFiles()
	all["boot/vmlinuz-6.8.0-100-generic"] = "k"
	all["boot/vmlinuz-6.8.0-139-generic"] = "k"
	for k, v := range files {
		all[k] = v
	}
	facts, err := ParseBareMetalFacts(newBMFixture(t, "gpt", goodESP, all).run(t))
	if err != nil {
		t.Fatal(err)
	}
	return facts.Kernel
}

// ubuntuGrubCfg is the shape grub-mkconfig writes on Ubuntu: the newest kernel first, the others in a submenu.
const ubuntuGrubCfg = `function load_video {
  insmod all_video
}
if [ "${next_entry}" ] ; then
   set default="${next_entry}"
else
   set default="0"
fi
menuentry 'Ubuntu' --class ubuntu $menuentry_id_option 'gnulinux-simple-u1' {
	linux	/boot/vmlinuz-6.8.0-139-generic root=UUID=u1 ro
	initrd	/boot/initrd.img-6.8.0-139-generic
}
submenu 'Advanced options for Ubuntu' $menuentry_id_option 'gnulinux-advanced-u1' {
	menuentry 'Ubuntu, with Linux 6.8.0-139-generic' --class ubuntu $menuentry_id_option 'gnulinux-6.8.0-139-generic-advanced-u1' {
		linux	/boot/vmlinuz-6.8.0-139-generic root=UUID=u1 ro
	}
	menuentry 'Ubuntu, with Linux 6.8.0-139-generic (recovery mode)' $menuentry_id_option 'gnulinux-6.8.0-139-generic-recovery-u1' {
		linux	/boot/vmlinuz-6.8.0-139-generic root=UUID=u1 ro single
	}
	menuentry 'Ubuntu, with Linux 6.8.0-100-generic' --class ubuntu $menuentry_id_option 'gnulinux-6.8.0-100-generic-advanced-u1' {
		linux	/boot/vmlinuz-6.8.0-100-generic root=UUID=u1 ro
	}
}
`

func TestBMCheckTakesTheKernelGrubBootsNotTheHighest(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"no setting": {nil, "6.8.0-139-generic"},
		"default 0":  {map[string]string{"etc/default/grub": "GRUB_DEFAULT=0\n"}, "6.8.0-139-generic"},
		"title path": {map[string]string{"etc/default/grub": "GRUB_DEFAULT=\"Advanced options for Ubuntu>Ubuntu, with Linux 6.8.0-100-generic\"\n"}, "6.8.0-100-generic"},
		"saved entry by id": {map[string]string{"etc/default/grub": "GRUB_DEFAULT=saved\n",
			"boot/grub/grubenv": "# GRUB Environment Block\nsaved_entry=gnulinux-advanced-u1>gnulinux-6.8.0-100-generic-advanced-u1\n#####\n"}, "6.8.0-100-generic"},
		"saved with none saved": {map[string]string{"etc/default/grub": "GRUB_DEFAULT=saved\n", "boot/grub/grubenv": "# GRUB Environment Block\n####\n"}, "6.8.0-139-generic"},
		"saved entry ignored when the default is not saved": {map[string]string{"etc/default/grub": "GRUB_DEFAULT=0\n",
			"boot/grub/grubenv": "saved_entry=gnulinux-6.8.0-100-generic-advanced-u1\n"}, "6.8.0-139-generic"},
		"next entry wins once": {map[string]string{"etc/default/grub": "GRUB_DEFAULT=0\n",
			"boot/grub/grubenv": "next_entry=gnulinux-advanced-u1>gnulinux-6.8.0-100-generic-advanced-u1\n"}, "6.8.0-100-generic"},
		"grub.d overrides the defaults file": {map[string]string{"etc/default/grub": "GRUB_DEFAULT=0\n",
			"etc/default/grub.d/50-pin.cfg": "GRUB_DEFAULT='Advanced options for Ubuntu>Ubuntu, with Linux 6.8.0-100-generic'\n"}, "6.8.0-100-generic"},
		"numeric path read from grub.cfg": {map[string]string{"etc/default/grub": "GRUB_DEFAULT=\"1>2\"\n", "boot/grub/grub.cfg": ubuntuGrubCfg}, "6.8.0-100-generic"},
		"numeric path without grub.cfg":   {map[string]string{"etc/default/grub": "GRUB_DEFAULT=\"1>2\"\n"}, "6.8.0-139-generic"},
		"later line wins":                 {map[string]string{"etc/default/grub": "GRUB_DEFAULT=\"Advanced options for Ubuntu>Ubuntu, with Linux 6.8.0-100-generic\"\n#GRUB_DEFAULT=0\nGRUB_DEFAULT=0\n"}, "6.8.0-139-generic"},
		"red hat boot loader spec": {map[string]string{"etc/default/grub": "GRUB_DEFAULT=saved\nGRUB_ENABLE_BLSCFG=true\n",
			"boot/grub2/grubenv": "saved_entry=0123abcd-6.8.0-100-generic\nkernelopts=root=x\n"}, "6.8.0-100-generic"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := kernelOf(t, c.files); got != c.want {
				t.Errorf("%s: kernel %q, want %q", name, got, c.want)
			}
		})
	}
}

// A /lib/modules folder left by a removed kernel has no /boot/vmlinuz, and GRUB cannot boot it.
func TestBMCheckIgnoresAModulesFolderWithNoKernelImage(t *testing.T) {
	t.Parallel()
	if got := kernelOf(t, map[string]string{"lib/modules/6.8.0-200-generic/modules.dep": "kernel/x.ko:\n"}); got != "6.8.0-139-generic" {
		t.Errorf("kernel %q", got)
	}
}

// A guest value that is not a kernel name is never used as one.
func TestBMCheckNeverTakesAKernelNameFromGrubSettings(t *testing.T) {
	t.Parallel()
	if got := kernelOf(t, map[string]string{"etc/default/grub": "GRUB_DEFAULT=\"$(touch /tmp/x)\"\n", "boot/grub/grub.cfg": "menuentry 'x' {\n\tlinux /boot/vmlinuz-$(id) ro\n}\n"}); got != "6.8.0-139-generic" {
		t.Errorf("kernel %q", got)
	}
}
