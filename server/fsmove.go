package server

// 跨文件系统的路径搬运。
//
// 为什么需要：归档要把 <data>/tasks/<id> 挪进 <data>/archives/tasks/.staging/<n>/payload/，
// 用的是 os.Rename。但部署时 data/tasks 常挂在独立 LV 上（dt1907 就是：
// /dev/mapper/ubuntu--vg-lv--tasks → /opt/artex/data/tasks），而 archives 在根盘。
// 跨设备 rename 返回 EXDEV（"invalid cross-device link"），归档直接失败：
//
//   stage task archive path /opt/artex/data/tasks/1:
//     rename ... : invalid cross-device link
//
// 表现就是：任务点归档 → archive_failed，任务还在，删也删不掉（旧版删除还有
// 一个 paused 死锁）。
//
// 修法：rename 失败且判定为 EXDEV 时，降级成"递归复制 + 删除源"。同设备时
// 仍然走 rename（原子、快、保留硬链接与权限）。

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// isCrossDevice 判断错误是不是跨设备（EXDEV）。
func isCrossDevice(err error) bool {
	var le *os.LinkError
	if errors.As(err, &le) {
		return errors.Is(le.Err, syscall.EXDEV)
	}
	return errors.Is(err, syscall.EXDEV)
}

// movePath 把 src 搬到 dst。同设备用 rename；跨设备时递归复制再删源。
func movePath(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else if !isCrossDevice(err) {
		return err
	}
	// 跨设备：先复制，成功后再删源。复制中途失败时源还在，可重试。
	if err := copyTree(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

// copyTree 递归复制文件/目录/symlink，保留权限位。
func copyTree(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	case info.IsDir():
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	default:
		return copyFile(src, dst, info.Mode().Perm())
	}
}

// copyFile 复制单个文件。
func copyFile(src, dst string, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
