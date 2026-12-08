package worker

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// A Classic virtual server that was captured into an image and exported to Object Storage (way I, spec 5.5) is read by the
// worker one disk at a time: classic-image-fetch.sh downloads the exported VHD from the direct endpoint and converts it onto
// the disk's target volume. The control side makes a fresh token for each disk, so a long copy never relies on one that is out
// of date. The state files are those of the rescue fetch, so ClassicStatus and StopClassicFetch serve this fetch too.

// ClassicImageFetch is one disk to fetch. Host is the direct Object Storage endpoint; Bucket and Key name the exported object;
// Target is the target device without /dev; ObjectBytes is the object's size and DiskBytes the disk's current size, read from the
// VHD footer, which the worker holds the file to. Token is an IAM access token; it goes to the worker on standard input only.
type ClassicImageFetch struct {
	Host, Bucket, Key, Target string
	ObjectBytes, DiskBytes    int64
	Token                     string
}

var (
	imageHostRE   = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}$`)
	imageBucketRE = regexp.MustCompile(`^[a-z0-9.-]{3,63}$`)
	imageKeyRE    = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)
)

func (f ClassicImageFetch) check() error {
	switch {
	case !classicDstRE.MatchString(f.Target):
		return fmt.Errorf("the target %q is not one the worker accepts", f.Target)
	case !imageHostRE.MatchString(f.Host):
		return fmt.Errorf("the Object Storage host %q is not one the worker accepts", f.Host)
	case !imageBucketRE.MatchString(f.Bucket):
		return fmt.Errorf("the bucket %q is not one the worker accepts", f.Bucket)
	case !imageKeyRE.MatchString(f.Key) || strings.Contains(f.Key, "..") || strings.HasPrefix(f.Key, "/"):
		return fmt.Errorf("the object %q is not one the worker accepts", f.Key)
	case f.DiskBytes <= 0 || f.ObjectBytes < 0:
		return errors.New("the exported disk's sizes are not usable")
	case f.Token == "" || strings.ContainsAny(f.Token, " \t\r\n\x00") || strings.ContainsFunc(f.Token, func(r rune) bool { return r < 0x20 }):
		return errors.New("the Object Storage token is empty or holds a space or a control character")
	}
	return nil
}

// StartClassicImageFetch starts the detached fetch of one exported disk and returns at once. The token goes on standard
// input; the script text, which is part of the command line, holds no secret.
func (s *Session) StartClassicImageFetch(ctx context.Context, f ClassicImageFetch) error {
	if err := f.check(); err != nil {
		return err
	}
	body, err := fetchScript("classic-image-fetch.sh")
	if err != nil {
		return err
	}
	env := envHeader(map[string]string{"TARGET": f.Target, "HOST": f.Host, "BUCKET": f.Bucket, "KEY": f.Key,
		"OBJECT_BYTES": strconv.FormatInt(f.ObjectBytes, 10), "DISK_BYTES": strconv.FormatInt(f.DiskBytes, 10)})
	in := "TOKEN " + base64.StdEncoding.EncodeToString([]byte(f.Token)) + "\n"
	if _, err := s.R.RunInput(ctx, env+string(body), strings.NewReader(in)); err != nil {
		return fmt.Errorf("could not start the fetch of the exported disk: %w", err)
	}
	return nil
}
