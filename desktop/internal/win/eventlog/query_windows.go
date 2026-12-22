//go:build windows

package eventlog

import (
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"phone_mon/desktop/internal/win/classify"
)

var (
	wevtapi       = windows.NewLazySystemDLL("wevtapi.dll")
	procEvtQuery  = wevtapi.NewProc("EvtQuery")
	procEvtNext   = wevtapi.NewProc("EvtNext")
	procEvtRender = wevtapi.NewProc("EvtRender")
	procEvtClose  = wevtapi.NewProc("EvtClose")
)

const (
	evtQueryChannelPath      = 0x1
	evtQueryForwardDirection = 0x100
	evtRenderEventXml        = 1
	maxEventsPerPoll         = 32
	clockThresholdMs         = 5 * 60 * 1000
)

// Poll4616 queries the Windows Security Event Log for Event ID 4616 records since sinceMs
// and returns any clock-tamper or BIOS-drift alerts matching allowedSIDs.
func Poll4616(sinceMs int64, allowedSIDs map[string]bool) []string {
	if procEvtQuery.Find() != nil {
		return nil
	}
	channelPtr, err := windows.UTF16PtrFromString("Security")
	if err != nil {
		return nil
	}
	sinceISO := time.UnixMilli(sinceMs).UTC().Format("2006-01-02T15:04:05.000Z")
	query := fmt.Sprintf("*[System[(EventID=4616) and TimeCreated[@SystemTime>='%s']]]", sinceISO)
	queryPtr, err := windows.UTF16PtrFromString(query)
	if err != nil {
		return nil
	}

	hResults, _, _ := procEvtQuery.Call(
		0,
		uintptr(unsafe.Pointer(channelPtr)),
		uintptr(unsafe.Pointer(queryPtr)),
		evtQueryChannelPath|evtQueryForwardDirection,
	)
	if hResults == 0 {
		return nil
	}
	defer func() {
		_, _, _ = procEvtClose.Call(hResults)
	}()

	var alerts []string
	var handles [maxEventsPerPoll]uintptr
	var returned uint32
	r1, _, _ := procEvtNext.Call(
		hResults,
		uintptr(len(handles)),
		uintptr(unsafe.Pointer(&handles[0])),
		1000,
		0,
		uintptr(unsafe.Pointer(&returned)),
	)
	if r1 == 0 || returned == 0 {
		return nil
	}
	for i := uint32(0); i < returned; i++ {
		hEv := handles[i]
		if hEv == 0 {
			continue
		}
		if xmlStr := renderEventXML(hEv); xmlStr != "" {
			if ev, ok := Parse4616XML(xmlStr); ok {
				if alert, flagged := classify.EvaluateEvent4616(ev, allowedSIDs, clockThresholdMs); flagged {
					alerts = append(alerts, alert)
				}
			}
		}
		_, _, _ = procEvtClose.Call(hEv)
	}
	return alerts
}

func renderEventXML(hEv uintptr) string {
	var bufUsed, propCount uint32
	_, _, _ = procEvtRender.Call(
		0,
		hEv,
		evtRenderEventXml,
		0,
		0,
		uintptr(unsafe.Pointer(&bufUsed)),
		uintptr(unsafe.Pointer(&propCount)),
	)
	if bufUsed == 0 || bufUsed > 64*1024 {
		return ""
	}
	buf := make([]uint16, bufUsed/2+1)
	ok, _, _ := procEvtRender.Call(
		0,
		hEv,
		evtRenderEventXml,
		uintptr(len(buf)*2),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufUsed)),
		uintptr(unsafe.Pointer(&propCount)),
	)
	if ok == 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}
