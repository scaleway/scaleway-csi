package driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type stubDiskUtils struct {
	DiskUtils

	devicePathErr error
	mounted       map[string]bool
	closeErrs     []error
	closeCalls    int
}

func (s *stubDiskUtils) GetDevicePath(volumeID string) (string, error) {
	if s.devicePathErr != nil {
		return "", s.devicePathErr
	}
	return devicePath(volumeID), nil
}

func (s *stubDiskUtils) IsMounted(targetPath string) bool {
	return s.mounted[targetPath]
}

func (s *stubDiskUtils) Unmount(target string) error {
	delete(s.mounted, target)
	if err := os.Remove(target); err != nil {
		return fmt.Errorf("failed to remove target %s: %w", target, err)
	}
	return nil
}

func (s *stubDiskUtils) CloseDevice(volumeID string) error {
	idx := s.closeCalls
	s.closeCalls++
	if idx < len(s.closeErrs) {
		return s.closeErrs[idx]
	}
	return nil
}

func TestNodeUnstageVolume(t *testing.T) {
	t.Parallel()

	const volumeID = "fr-par-1/c3be79a0-aa3f-4189-aac2-ac7f41eda819"

	t.Run("retry after failed CloseDevice still closes mapper when staging path was removed", func(t *testing.T) {
		t.Parallel()

		stagingPath := filepath.Join(t.TempDir(), "staging")
		if err := os.Mkdir(stagingPath, 0o750); err != nil {
			t.Fatalf("failed to create staging dir: %v", err)
		}

		du := &stubDiskUtils{
			mounted:   map[string]bool{stagingPath: true},
			closeErrs: []error{errors.New("device busy"), nil},
		}
		ns := &nodeService{diskUtils: du}

		req := &csi.NodeUnstageVolumeRequest{
			VolumeId:          volumeID,
			StagingTargetPath: stagingPath,
		}

		// First attempt unmounts (removing stagingPath) and fails on CloseDevice.
		_, err := ns.NodeUnstageVolume(context.Background(), req)
		if status.Code(err) != codes.Internal {
			t.Fatalf("expected Internal error on first attempt, got: %v", err)
		}
		if _, statErr := os.Stat(stagingPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected stagingPath to be removed by Unmount, stat err: %v", statErr)
		}
		if du.closeCalls != 1 {
			t.Fatalf("expected 1 CloseDevice call, got %d", du.closeCalls)
		}

		// Retry should not fail with NotFound; it must close the LUKS device and succeed.
		_, err = ns.NodeUnstageVolume(context.Background(), req)
		if err != nil {
			t.Fatalf("expected nil error on retry, got: %v", err)
		}
		if du.closeCalls != 2 {
			t.Fatalf("expected 2 CloseDevice calls after retry, got %d", du.closeCalls)
		}
	})

	t.Run("idempotent when staging path does not exist", func(t *testing.T) {
		t.Parallel()

		stagingPath := filepath.Join(t.TempDir(), "missing-staging")
		du := &stubDiskUtils{mounted: map[string]bool{}}
		ns := &nodeService{diskUtils: du}

		_, err := ns.NodeUnstageVolume(context.Background(), &csi.NodeUnstageVolumeRequest{
			VolumeId:          volumeID,
			StagingTargetPath: stagingPath,
		})
		if err != nil {
			t.Fatalf("expected nil error when staging path is absent, got: %v", err)
		}
		if du.closeCalls != 1 {
			t.Fatalf("expected 1 CloseDevice call, got %d", du.closeCalls)
		}
	})

	t.Run("returns NotFound when device is not attached", func(t *testing.T) {
		t.Parallel()

		du := &stubDiskUtils{devicePathErr: os.ErrNotExist}
		ns := &nodeService{diskUtils: du}

		_, err := ns.NodeUnstageVolume(context.Background(), &csi.NodeUnstageVolumeRequest{
			VolumeId:          volumeID,
			StagingTargetPath: filepath.Join(t.TempDir(), "staging"),
		})
		if status.Code(err) != codes.NotFound {
			t.Fatalf("expected NotFound when device is missing, got: %v", err)
		}
		if du.closeCalls != 0 {
			t.Fatalf("expected 0 CloseDevice calls, got %d", du.closeCalls)
		}
	})

	t.Run("returns InvalidArgument when stagingTargetPath is empty", func(t *testing.T) {
		t.Parallel()

		ns := &nodeService{diskUtils: &stubDiskUtils{}}

		_, err := ns.NodeUnstageVolume(context.Background(), &csi.NodeUnstageVolumeRequest{
			VolumeId:          volumeID,
			StagingTargetPath: "",
		})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("expected InvalidArgument when stagingTargetPath is empty, got: %v", err)
		}
	})
}
