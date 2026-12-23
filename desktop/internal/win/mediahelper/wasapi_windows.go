//go:build windows

package mediahelper

import (
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"phone_mon/desktop/internal/win/classify"
)

var (
	ole32                = windows.NewLazySystemDLL("ole32.dll")
	procCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	procCoUninitialize   = ole32.NewProc("CoUninitialize")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procPropVariantClear = ole32.NewProc("PropVariantClear")
)

const (
	coinitMultithreaded = 0x0
	clsctxAll           = 0x17
	eRender             = 0
	eMultimedia         = 1
	stgmRead            = 0
	vtUI4               = 19
	vtLPWSTR            = 31
)

var (
	clsidMMDeviceEnumerator = windows.GUID{
		Data1: 0xBCDE0395,
		Data2: 0xE52F,
		Data3: 0x467C,
		Data4: [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E},
	}
	iidIMMDeviceEnumerator = windows.GUID{
		Data1: 0xA95664D2,
		Data2: 0x9614,
		Data3: 0x4F35,
		Data4: [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6},
	}
	pkeyAudioEndpointFormFactor = propertyKey{
		FmtID: windows.GUID{
			Data1: 0x1DA5D803,
			Data2: 0xD492,
			Data3: 0x4EDD,
			Data4: [8]byte{0x8C, 0x23, 0xE0, 0xC0, 0xFF, 0xEE, 0x7F, 0x0E},
		},
		PID: 0,
	}
	pkeyDeviceInstanceID = propertyKey{
		FmtID: windows.GUID{
			Data1: 0x78C34FC8,
			Data2: 0x104A,
			Data3: 0x4ACA,
			Data4: [8]byte{0x9E, 0xA4, 0x52, 0x4D, 0x52, 0x99, 0x6E, 0x57},
		},
		PID: 256,
	}
)

type propertyKey struct {
	FmtID windows.GUID
	PID   uint32
}

// propVariant matches the 64-bit Windows PROPVARIANT layout (24 bytes on amd64/arm64).
type propVariant struct {
	VT         uint16
	Reserved1  uint16
	Reserved2  uint16
	Reserved3  uint16
	Val        uintptr
	ValPadding uintptr
}

func comVtableSlot(obj uintptr, index uintptr) uintptr {
	vtable := *(*uintptr)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Pointer(vtable + index*unsafe.Sizeof(uintptr(0))))
}

func comRelease(obj uintptr) {
	if obj == 0 {
		return
	}
	_, _, _ = syscall.SyscallN(comVtableSlot(obj, 2), obj)
}

// queryDefaultAudioOutput queries the active default WASAPI multimedia render endpoint
// via IMMDeviceEnumerator and classifies it into earphones_bt, earphones_wired, speaker, or other.
func queryDefaultAudioOutput() string {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	// S_OK (0) or S_FALSE (1) require a matching CoUninitialize; RPC_E_CHANGED_MODE (0x80010106) does not.
	if hr == 0 || hr == 1 {
		defer func() {
			_, _, _ = procCoUninitialize.Call()
		}()
	}

	var enumerator uintptr
	hr, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)),
		0,
		clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)),
		uintptr(unsafe.Pointer(&enumerator)),
	)
	if hr != 0 || enumerator == 0 {
		return "speaker"
	}
	defer comRelease(enumerator)

	// IMMDeviceEnumerator::GetDefaultAudioEndpoint (vtable slot 4)
	var device uintptr
	hr, _, _ = syscall.SyscallN(
		comVtableSlot(enumerator, 4),
		enumerator,
		eRender,
		eMultimedia,
		uintptr(unsafe.Pointer(&device)),
	)
	if hr != 0 || device == 0 {
		return "speaker"
	}
	defer comRelease(device)

	// IMMDevice::OpenPropertyStore (vtable slot 4)
	var store uintptr
	hr, _, _ = syscall.SyscallN(
		comVtableSlot(device, 4),
		device,
		stgmRead,
		uintptr(unsafe.Pointer(&store)),
	)
	if hr != 0 || store == 0 {
		return "speaker"
	}
	defer comRelease(store)

	formFactor := readPropUint32(store, &pkeyAudioEndpointFormFactor)
	instanceID := readPropString(store, &pkeyDeviceInstanceID)
	return classify.AudioOutput(instanceID, int(formFactor))
}

func readPropUint32(store uintptr, key *propertyKey) uint32 {
	var pv propVariant
	// IPropertyStore::GetValue (vtable slot 5)
	hr, _, _ := syscall.SyscallN(
		comVtableSlot(store, 5),
		store,
		uintptr(unsafe.Pointer(key)),
		uintptr(unsafe.Pointer(&pv)),
	)
	if hr != 0 {
		return 0
	}
	defer func() {
		_, _, _ = procPropVariantClear.Call(uintptr(unsafe.Pointer(&pv)))
	}()
	if pv.VT == vtUI4 {
		return uint32(pv.Val)
	}
	return 0
}

func readPropString(store uintptr, key *propertyKey) string {
	var pv propVariant
	// IPropertyStore::GetValue (vtable slot 5)
	hr, _, _ := syscall.SyscallN(
		comVtableSlot(store, 5),
		store,
		uintptr(unsafe.Pointer(key)),
		uintptr(unsafe.Pointer(&pv)),
	)
	if hr != 0 {
		return ""
	}
	defer func() {
		_, _, _ = procPropVariantClear.Call(uintptr(unsafe.Pointer(&pv)))
	}()
	if pv.VT == vtLPWSTR && pv.Val != 0 {
		return windows.UTF16PtrToString((*uint16)(unsafe.Pointer(pv.Val)))
	}
	return ""
}
