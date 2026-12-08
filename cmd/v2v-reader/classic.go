package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/neil1taylor/vsphere-2-vpc/internal/classiccopy"
)

// exitCode is the code the fetch script reads: 5 for a source that cannot be read, 6 for a target that cannot be written.
func exitCode(err error) int {
	var re *classiccopy.ReadError
	var we *classiccopy.WriteError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &re):
		return 5
	case errors.As(err, &we):
		return 6
	}
	return 1
}

func bootArg(s string) (bool, error) {
	switch s {
	case "0":
		return false, nil
	case "1":
		return true, nil
	}
	return false, fmt.Errorf("BOOT is 0 or 1, not %q", s)
}

// classicList prints "<bytes to write> whole|used". Why a whole disk was chosen goes to stderr, the fetch's log.
func classicList(args []string, out io.Writer) error {
	if len(args) != 3 {
		return errors.New("classic-list needs SRC BOOT OUT")
	}
	boot, err := bootArg(args[1])
	if err != nil {
		return err
	}
	r, err := classiccopy.List(args[0], boot, args[2], classiccopy.NewFsck(), func(s string) { fmt.Fprintln(os.Stderr, s) })
	if err != nil {
		return err
	}
	kind := "used"
	if r.Whole {
		kind = "whole"
	}
	_, err = fmt.Fprintf(out, "%d %s\n", r.Total, kind)
	return err
}

func classicCopy(args []string) error {
	if len(args) != 7 {
		return errors.New("classic-copy needs SRC DST BOOT OUT PROGRESS BEFORE TOTAL")
	}
	boot, err := bootArg(args[2])
	if err != nil {
		return err
	}
	before, err1 := strconv.ParseUint(args[5], 10, 64)
	total, err2 := strconv.ParseUint(args[6], 10, 64)
	if err1 != nil || err2 != nil {
		return errors.New("BEFORE and TOTAL are whole numbers")
	}
	return classiccopy.Run(args[0], args[1], boot, args[3], args[4], before, total, classiccopy.NewFsck(), func(s string) { fmt.Fprintln(os.Stderr, s) })
}
