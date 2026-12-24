//go:build cgo

package service

/*
#include <launch.h>
#include <stdlib.h>
*/
import "C"

import (
	"os"
	"syscall"
	"unsafe"
)

// launchdSockets takes ownership of the sockets that launchd opened for this job.
// See launch_activate_socket(3), which has no equivalent outside the C API.
func launchdSockets(name string) ([]*os.File, error) {
	cName := C.CString(name)
	defer C.free(unsafe.Pointer(cName))
	var descriptors *C.int
	var count C.size_t
	if code := C.launch_activate_socket(cName, &descriptors, &count); code != 0 { //nolint:gocritic // False positive in generated cgo code.
		return nil, syscall.Errno(code)
	}
	defer C.free(unsafe.Pointer(descriptors))
	var files []*os.File
	for _, descriptor := range unsafe.Slice(descriptors, count) {
		files = append(files, os.NewFile(uintptr(descriptor), name))
	}
	return files, nil
}
