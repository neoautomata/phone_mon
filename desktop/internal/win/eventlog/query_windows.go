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
	evtQueryReverseDirection = 0x200
	evtRenderEventXml        = 1
	maxEventsPerPoll         = 32
	clockThresholdMs         = 5 * 60 * 1000
)

// Poll4616 queries the Windows Security Event Log for Event ID 4616 records.
// When lastRecordID > 0, it filters by EventRecordID so backward clock edits stay visible.
// It returns matching alerts and the highest observed EventRecordID.
func Poll4616(sinceMs int64, lastRecordID uint64, allowedSIDs map[string]bool) ([]string, uint64) {
	if procEvtQuery.Find() != nil {
		return nil, lastRecordID
	}
	channelPtr, err := windows.UTF16PtrFromString("Security")
	if err != nil {
		return nil, lastRecordID
	}
	var query string
	if lastRecordID > 0 {
		query = fmt.Sprintf("*[System[(EventID=4616) and (EventRecordID>%d)]]", lastRecordID)
	} else {
		sinceISO := time.UnixMilli(sinceMs).UTC().Format("2006-01-02T15:04:05.000Z")
		query = fmt.Sprintf("*[System[(EventID=4616) and TimeCreated[@SystemTime>='%s']]]", sinceISO)
	}
	queryPtr, err := windows.UTF16PtrFromString(query)
	if err != nil {
		return nil, lastRecordID
	}

	// Win32 EvtQuery returns 0 on failure. Polling does not need the last-error code.
	hResults, _, _ := procEvtQuery.Call(
		0,
		uintptr(unsafe.Pointer(channelPtr)),
		uintptr(unsafe.Pointer(queryPtr)),
		evtQueryChannelPath|evtQueryForwardDirection,
	)
	if hResults == 0 {
		return nil, lastRecordID
	}
	defer func() {
		// Ignore handle close error after event query finishes.
		_, _, _ = procEvtClose.Call(hResults)
	}()

	var alerts []string
	maxRecordID := lastRecordID
	var handles [maxEventsPerPoll]uintptr
	var returned uint32
	// Win32 EvtNext returns 0 when no more matching events exist.
	r1, _, _ := procEvtNext.Call(
		hResults,
		uintptr(len(handles)),
		uintptr(unsafe.Pointer(&handles[0])),
		1000,
		0,
		uintptr(unsafe.Pointer(&returned)),
	)
	if r1 != 0 && returned > 0 {
		for i := uint32(0); i < returned; i++ {
			hEv := handles[i]
			if hEv == 0 {
				continue
			}
			if xmlStr := renderEventXML(hEv); xmlStr != "" {
				if ev, recID, ok := Parse4616XML(xmlStr); ok {
					if recID > maxRecordID {
						maxRecordID = recID
					}
					if alert, flagged := classify.EvaluateEvent4616(ev, allowedSIDs, clockThresholdMs); flagged {
						alerts = append(alerts, alert)
					}
				}
			}
			// Ignore handle close error after rendering the event.
			_, _, _ = procEvtClose.Call(hEv)
		}
	}
	if maxRecordID == 0 {
		if latest := latestSecurityRecordID(channelPtr); latest > 0 {
			maxRecordID = latest
		}
	}
	return alerts, maxRecordID
}

func latestSecurityRecordID(channelPtr *uint16) uint64 {
	queryPtr, err := windows.UTF16PtrFromString("*")
	if err != nil {
		return 0
	}
	// Win32 EvtQuery returns 0 on failure. Fallback keeps lastRecordID at 0.
	hResults, _, _ := procEvtQuery.Call(
		0,
		uintptr(unsafe.Pointer(channelPtr)),
		uintptr(unsafe.Pointer(queryPtr)),
		evtQueryChannelPath|evtQueryReverseDirection,
	)
	if hResults == 0 {
		return 0
	}
	defer func() {
		// Ignore handle close error after reverse query finishes.
		_, _, _ = procEvtClose.Call(hResults)
	}()

	var hEv uintptr
	var returned uint32
	// Win32 EvtNext returns 0 when the Security channel has no readable events.
	r1, _, _ := procEvtNext.Call(
		hResults,
		1,
		uintptr(unsafe.Pointer(&hEv)),
		1000,
		0,
		uintptr(unsafe.Pointer(&returned)),
	)
	if r1 == 0 || returned == 0 || hEv == 0 {
		return 0
	}
	defer func() {
		// Ignore handle close error after reading the latest record ID.
		_, _, _ = procEvtClose.Call(hEv)
	}()
	if xmlStr := renderEventXML(hEv); xmlStr != "" {
		return parseRecordID(xmlStr)
	}
	return 0
}

func renderEventXML(hEv uintptr) string {
	var bufUsed, propCount uint32
	// First EvtRender call intentionally fails with insufficient buffer to obtain bufUsed.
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
	// Win32 EvtRender returns 0 on failure. Caller treats an empty string as an unreadable event.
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
