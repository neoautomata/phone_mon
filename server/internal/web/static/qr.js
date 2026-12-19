"use strict";
// Minimal ISO/IEC 18004 QR Code generator (Byte mode, EC Level M, Versions 1-12) that outputs SVG.
// Zero external dependencies keep strict Content-Security-Policy (default-src 'self') intact.
((global) => {
    const ATTR_ESCAPE_MAP = {
        "&": "&amp;",
        "<": "&lt;",
        ">": "&gt;",
        '"': "&quot;",
        "'": "&#39;",
    };
    function escapeAttr(val) {
        return val.replace(/[&<>"']/g, (c) => ATTR_ESCAPE_MAP[c] ?? c);
    }
    // Version metadata for EC Level M: [totalCodewords, ecPerBlock, numBlocksGroup1, dataPerBlockG1, numBlocksGroup2, dataPerBlockG2]
    const VERSION_TABLE = [
        null,
        [26, 10, 1, 16, 0, 0],
        [44, 16, 1, 28, 0, 0],
        [70, 26, 1, 44, 0, 0],
        [100, 18, 2, 32, 0, 0],
        [134, 24, 2, 43, 0, 0],
        [172, 16, 4, 27, 0, 0],
        [196, 18, 4, 31, 0, 0],
        [242, 22, 2, 38, 2, 39],
        [292, 22, 3, 36, 2, 37],
        [346, 26, 4, 43, 1, 44],
        [404, 30, 1, 50, 4, 51],
        [466, 22, 6, 36, 2, 37],
    ];
    const ALIGNMENT_PATTERNS = [
        null,
        [],
        [6, 18],
        [6, 22],
        [6, 26],
        [6, 30],
        [6, 34],
        [6, 22, 38],
        [6, 24, 42],
        [6, 26, 46],
        [6, 28, 50],
        [6, 30, 54],
        [6, 32, 58],
    ];
    // Format strings for EC Level M (00) + mask 0..7, precomputed with BCH(15,5) and XOR 0x5412.
    const FORMAT_INFO_M = [
        0x5412, 0x5125, 0x5e7c, 0x5b4b, 0x45f9, 0x40ce, 0x4f97, 0x4aa0,
    ];
    // Version info bits (18-bit Golay) for versions 7..12.
    const VERSION_INFO = {
        7: 0x07c94,
        8: 0x085bc,
        9: 0x09a99,
        10: 0x0a4d3,
        11: 0x0bbf6,
        12: 0x0c762,
    };
    function gfMul(a, b) {
        let res = 0;
        for (let i = 0; i < 8; i++) {
            if ((b & 1) !== 0)
                res ^= a;
            const hi = a & 0x80;
            a = (a << 1) & 0xff;
            if (hi !== 0)
                a ^= 0x1d;
            b >>= 1;
        }
        return res;
    }
    function rsGeneratorPoly(degree) {
        let poly = [1];
        let root = 1;
        for (let i = 0; i < degree; i++) {
            const next = new Array(poly.length + 1).fill(0);
            for (let j = 0; j < poly.length; j++) {
                const coeff = poly[j] ?? 0;
                next[j] = (next[j] ?? 0) ^ coeff;
                next[j + 1] = (next[j + 1] ?? 0) ^ gfMul(coeff, root);
            }
            poly = next;
            root = gfMul(root, 2);
        }
        return poly;
    }
    function rsRemainder(data, ecLen) {
        const gen = rsGeneratorPoly(ecLen);
        const rem = new Array(ecLen).fill(0);
        for (let i = 0; i < data.length; i++) {
            const head = rem.shift() ?? 0;
            const factor = (data[i] ?? 0) ^ head;
            rem.push(0);
            for (let j = 0; j < ecLen; j++) {
                rem[j] = (rem[j] ?? 0) ^ gfMul(gen[j + 1] ?? 0, factor);
            }
        }
        return rem;
    }
    function utf8Bytes(str) {
        return Array.from(new TextEncoder().encode(str));
    }
    function getVersionSpec(version) {
        const spec = VERSION_TABLE[version];
        if (!spec) {
            throw new Error(`Unsupported QR version: ${version}`);
        }
        return spec;
    }
    function chooseVersion(byteLen) {
        for (let v = 1; v < VERSION_TABLE.length; v++) {
            const t = getVersionSpec(v);
            const dataCap = t[2] * t[3] + t[4] * t[5];
            const countBits = v <= 9 ? 8 : 16;
            const neededBytes = Math.ceil((4 + countBits + byteLen * 8) / 8);
            if (neededBytes <= dataCap)
                return v;
        }
        throw new Error("QR payload exceeds supported length");
    }
    function buildCodewords(bytes, version) {
        const t = getVersionSpec(version);
        const dataCap = t[2] * t[3] + t[4] * t[5];
        const bits = [];
        const pushBits = (val, len) => {
            for (let i = len - 1; i >= 0; i--) {
                bits.push((val >> i) & 1);
            }
        };
        // Byte mode indicator (0100) + length + payload.
        pushBits(0x4, 4);
        pushBits(bytes.length, version <= 9 ? 8 : 16);
        for (const b of bytes)
            pushBits(b, 8);
        // Terminator up to 4 zero bits.
        const capBits = dataCap * 8;
        const termLen = Math.min(4, capBits - bits.length);
        for (let i = 0; i < termLen; i++)
            bits.push(0);
        while (bits.length % 8 !== 0)
            bits.push(0);
        const data = [];
        for (let i = 0; i < bits.length; i += 8) {
            let b = 0;
            for (let j = 0; j < 8; j++)
                b = (b << 1) | (bits[i + j] ?? 0);
            data.push(b);
        }
        const padBytes = [0xec, 0x11];
        let padIdx = 0;
        while (data.length < dataCap) {
            data.push(padBytes[padIdx % 2] ?? 0xec);
            padIdx++;
        }
        const ecPerBlock = t[1];
        const g1Blocks = t[2];
        const g1Size = t[3];
        const g2Blocks = t[4];
        const g2Size = t[5];
        const dataBlocks = [];
        const ecBlocks = [];
        let offset = 0;
        for (let i = 0; i < g1Blocks; i++) {
            const blk = data.slice(offset, offset + g1Size);
            offset += g1Size;
            dataBlocks.push(blk);
            ecBlocks.push(rsRemainder(blk, ecPerBlock));
        }
        for (let i = 0; i < g2Blocks; i++) {
            const blk = data.slice(offset, offset + g2Size);
            offset += g2Size;
            dataBlocks.push(blk);
            ecBlocks.push(rsRemainder(blk, ecPerBlock));
        }
        const result = [];
        const maxDataLen = Math.max(g1Size, g2Size);
        for (let i = 0; i < maxDataLen; i++) {
            for (const blk of dataBlocks) {
                const v = blk[i];
                if (v !== undefined)
                    result.push(v);
            }
        }
        for (let i = 0; i < ecPerBlock; i++) {
            for (const blk of ecBlocks) {
                const v = blk[i];
                if (v !== undefined)
                    result.push(v);
            }
        }
        return result;
    }
    function createMatrix(version) {
        const size = version * 4 + 17;
        const modules = Array.from({ length: size }, () => new Array(size).fill(false));
        const isFunc = Array.from({ length: size }, () => new Array(size).fill(false));
        const setFunc = (r, c, dark) => {
            const modRow = modules[r];
            const funcRow = isFunc[r];
            if (modRow && funcRow && c >= 0 && c < size) {
                modRow[c] = dark;
                funcRow[c] = true;
            }
        };
        const drawFinder = (top, left) => {
            for (let r = -1; r <= 7; r++) {
                for (let c = -1; c <= 7; c++) {
                    const rr = top + r;
                    const cc = left + c;
                    if (rr < 0 || rr >= size || cc < 0 || cc >= size)
                        continue;
                    const dark = (r >= 0 && r <= 6 && (c === 0 || c === 6)) ||
                        (c >= 0 && c <= 6 && (r === 0 || r === 6)) ||
                        (r >= 2 && r <= 4 && c >= 2 && c <= 4);
                    setFunc(rr, cc, dark);
                }
            }
        };
        drawFinder(0, 0);
        drawFinder(0, size - 7);
        drawFinder(size - 7, 0);
        // Timing patterns.
        for (let i = 8; i < size - 8; i++) {
            setFunc(6, i, i % 2 === 0);
            setFunc(i, 6, i % 2 === 0);
        }
        // Alignment patterns.
        const pos = ALIGNMENT_PATTERNS[version] ?? [];
        for (let i = 0; i < pos.length; i++) {
            for (let j = 0; j < pos.length; j++) {
                const r = pos[i];
                const c = pos[j];
                if (r === undefined || c === undefined)
                    continue;
                if ((i === 0 && j === 0) ||
                    (i === 0 && j === pos.length - 1) ||
                    (i === pos.length - 1 && j === 0)) {
                    continue;
                }
                for (let dr = -2; dr <= 2; dr++) {
                    for (let dc = -2; dc <= 2; dc++) {
                        const dist = Math.max(Math.abs(dr), Math.abs(dc));
                        setFunc(r + dr, c + dc, dist !== 1);
                    }
                }
            }
        }
        // Reserve format info areas and dark module.
        for (let i = 0; i <= 8; i++) {
            if (i !== 6) {
                setFunc(8, i, false);
                setFunc(i, 8, false);
            }
        }
        for (let i = size - 8; i < size; i++) {
            setFunc(8, i, false);
            setFunc(i, 8, false);
        }
        setFunc(size - 8, 8, true);
        // Version info for v >= 7.
        if (version >= 7) {
            const vBits = VERSION_INFO[version] ?? 0;
            for (let i = 0; i < 18; i++) {
                const bit = ((vBits >> i) & 1) === 1;
                const a = Math.floor(i / 3);
                const b = size - 11 + (i % 3);
                setFunc(a, b, bit);
                setFunc(b, a, bit);
            }
        }
        return { size, modules, isFunc };
    }
    function placeData(matrix, codewords) {
        const { size, modules, isFunc } = matrix;
        let bitIdx = 0;
        const totalBits = codewords.length * 8;
        let upward = true;
        for (let right = size - 1; right >= 1; right -= 2) {
            if (right === 6)
                right = 5;
            for (let step = 0; step < size; step++) {
                const r = upward ? size - 1 - step : step;
                const funcRow = isFunc[r];
                const modRow = modules[r];
                if (!funcRow || !modRow)
                    continue;
                for (let dx = 0; dx < 2; dx++) {
                    const c = right - dx;
                    if (!funcRow[c]) {
                        let dark = false;
                        if (bitIdx < totalBits) {
                            const cw = codewords[bitIdx >> 3] ?? 0;
                            dark = ((cw >> (7 - (bitIdx & 7))) & 1) === 1;
                            bitIdx++;
                        }
                        modRow[c] = dark;
                    }
                }
            }
            upward = !upward;
        }
    }
    function applyMask(matrix, mask) {
        const { size, modules, isFunc } = matrix;
        const out = modules.map((row) => row.slice());
        for (let r = 0; r < size; r++) {
            const funcRow = isFunc[r];
            const outRow = out[r];
            if (!funcRow || !outRow)
                continue;
            for (let c = 0; c < size; c++) {
                if (funcRow[c])
                    continue;
                let invert = false;
                switch (mask) {
                    case 0:
                        invert = (r + c) % 2 === 0;
                        break;
                    case 1:
                        invert = r % 2 === 0;
                        break;
                    case 2:
                        invert = c % 3 === 0;
                        break;
                    case 3:
                        invert = (r + c) % 3 === 0;
                        break;
                    case 4:
                        invert = (Math.floor(r / 2) + Math.floor(c / 3)) % 2 === 0;
                        break;
                    case 5:
                        invert = ((r * c) % 2) + ((r * c) % 3) === 0;
                        break;
                    case 6:
                        invert = (((r * c) % 2) + ((r * c) % 3)) % 2 === 0;
                        break;
                    case 7:
                        invert = (((r + c) % 2) + ((r * c) % 3)) % 2 === 0;
                        break;
                    default:
                        break;
                }
                if (invert)
                    outRow[c] = !outRow[c];
            }
        }
        // Write format bits for mask.
        const fmt = FORMAT_INFO_M[mask] ?? 0;
        const fmtBit = (i) => ((fmt >> i) & 1) === 1;
        const setOut = (r, c, v) => {
            const row = out[r];
            if (row)
                row[c] = v;
        };
        for (let i = 0; i <= 5; i++)
            setOut(8, i, fmtBit(14 - i));
        setOut(8, 7, fmtBit(8));
        setOut(8, 8, fmtBit(7));
        setOut(7, 8, fmtBit(6));
        for (let i = 0; i <= 5; i++)
            setOut(5 - i, 8, fmtBit(5 - i));
        for (let i = 0; i < 8; i++)
            setOut(8, size - 1 - i, fmtBit(i));
        for (let i = 0; i < 7; i++)
            setOut(size - 7 + i, 8, fmtBit(14 - i));
        return out;
    }
    function penaltyScore(grid) {
        const n = grid.length;
        let score = 0;
        for (let r = 0; r < n; r++) {
            const row = grid[r];
            if (!row)
                continue;
            let runLen = 1;
            for (let c = 1; c < n; c++) {
                if (row[c] === row[c - 1]) {
                    runLen++;
                }
                else {
                    if (runLen >= 5)
                        score += 3 + (runLen - 5);
                    runLen = 1;
                }
            }
            if (runLen >= 5)
                score += 3 + (runLen - 5);
        }
        for (let c = 0; c < n; c++) {
            let runLen = 1;
            for (let r = 1; r < n; r++) {
                if (grid[r]?.[c] === grid[r - 1]?.[c]) {
                    runLen++;
                }
                else {
                    if (runLen >= 5)
                        score += 3 + (runLen - 5);
                    runLen = 1;
                }
            }
            if (runLen >= 5)
                score += 3 + (runLen - 5);
        }
        for (let r = 0; r < n - 1; r++) {
            const row = grid[r];
            const nextRow = grid[r + 1];
            if (!row || !nextRow)
                continue;
            for (let c = 0; c < n - 1; c++) {
                const v = row[c];
                if (v === row[c + 1] && v === nextRow[c] && v === nextRow[c + 1]) {
                    score += 3;
                }
            }
        }
        return score;
    }
    function renderSvg(text, pixelSize, ariaLabel) {
        const bytes = utf8Bytes(text);
        const version = chooseVersion(bytes.length);
        const codewords = buildCodewords(bytes, version);
        const matrix = createMatrix(version);
        placeData(matrix, codewords);
        let bestGrid = null;
        let bestScore = Infinity;
        for (let m = 0; m < 8; m++) {
            const candidate = applyMask(matrix, m);
            const s = penaltyScore(candidate);
            if (s < bestScore) {
                bestScore = s;
                bestGrid = candidate;
            }
        }
        if (!bestGrid) {
            throw new Error("QR matrix mask selection failed");
        }
        const n = bestGrid.length;
        const quiet = 4;
        const total = n + quiet * 2;
        const parts = [];
        for (let r = 0; r < n; r++) {
            const row = bestGrid[r];
            if (!row)
                continue;
            for (let c = 0; c < n; c++) {
                if (row[c]) {
                    parts.push(`M${c + quiet},${r + quiet}h1v1h-1z`);
                }
            }
        }
        const dim = pixelSize || 200;
        const labelText = ariaLabel?.trim() || "Device pairing QR code";
        return (`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${total} ${total}" ` +
            `width="${dim}" height="${dim}" role="img" aria-label="${escapeAttr(labelText)}" class="qr-svg">` +
            `<rect width="${total}" height="${total}" fill="#ffffff"/>` +
            `<path d="${parts.join("")}" fill="#0f172a"/>` +
            `</svg>`);
    }
    global.PhoneMonQR = { renderSvg };
})(globalThis);
