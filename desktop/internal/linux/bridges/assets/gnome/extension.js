// System-wide GNOME Shell extension (GNOME 46-49+) for PhoneMon.
// Reports only window metadata (wm_class, gtk_application_id, pid, keep_above)
// over the per-user Unix socket at $XDG_RUNTIME_DIR/phonemon-bridge.sock.
import Gio from 'gi://Gio';
import GLib from 'gi://GLib';
import {Extension} from 'resource:///org/gnome/shell/extensions/extension.js';

export default class PhoneMonBridgeExtension extends Extension {
    enable() {
        this._focusId = global.display.connect('notify::focus-window', () => {
            this._emitFocus();
        });
        this._timerId = GLib.timeout_add_seconds(GLib.PRIORITY_DEFAULT, 10, () => {
            this._emitFocus();
            return GLib.SOURCE_CONTINUE;
        });
        this._emitFocus();
    }

    disable() {
        if (this._focusId) {
            global.display.disconnect(this._focusId);
            this._focusId = 0;
        }
        if (this._timerId) {
            GLib.source_remove(this._timerId);
            this._timerId = 0;
        }
    }

    _emitFocus() {
        const win = global.display.focus_window;
        const payload = {
            type: 'focus',
            bridge: 'gnome-shell',
            ts_ms: Date.now(),
            wm_class: win ? (win.get_wm_class() || '') : '',
            app_id: win ? (win.get_gtk_application_id() || '') : '',
            pid: win ? (win.get_pid() || 0) : 0,
            keep_above: win ? Boolean(win.is_above()) : false,
        };
        this._send(payload);
    }

    _send(obj) {
        const runtimeDir = GLib.get_user_runtime_dir();
        if (!runtimeDir) return;
        const sockPath = `${runtimeDir}/phonemon-bridge.sock`;
        try {
            const client = new Gio.SocketClient();
            const addr = Gio.UnixSocketAddress.new(sockPath);
            const conn = client.connect(addr, null);
            const out = conn.get_output_stream();
            out.write_all(`${JSON.stringify(obj)}\n`, null);
            conn.close(null);
        } catch (_err) {
            // Unmonitored users do not run the helper. Ignore connection errors.
        }
    }
}
