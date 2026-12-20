// KDE Plasma 6 KWin JavaScript bridge for PhoneMon.
// Uses Plasma 6 workspace.windowActivated and callDBus.
// GNOME uses $XDG_RUNTIME_DIR/phonemon-bridge.sock.
// The daemon keeps windowOK false until a bridge reports focus.
function reportWindow(win) {
    if (!win) {
        return;
    }
    var appId = win.desktopFileName || win.resourceClass || "";
    var pid = win.pid || 0;
    var keepAbove = Boolean(win.keepAbove);
    callDBus(
        "com.neoautomata.PhoneMonHelper",
        "/Bridge",
        "com.neoautomata.PhoneMonHelper",
        "ReportFocus",
        String(appId),
        Number(pid),
        Boolean(keepAbove)
    );
}

workspace.windowActivated.connect(reportWindow);
if (workspace.activeWindow) {
    reportWindow(workspace.activeWindow);
}
