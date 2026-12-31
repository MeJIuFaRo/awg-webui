import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import test from 'node:test';
import {runInNewContext} from 'node:vm';

const source = readFileSync(new URL('../web/vendor/local-qr.js', import.meta.url), 'utf8');
const png = 'data:image/png;base64,iVBORw0KGgo=';

function browser() {
  const canvases = [];
  const document = {
    createElement(tag) {
      assert.equal(tag, 'canvas');
      const fills = [];
      const canvas = {
        fills,
        getContext(type) {
          assert.equal(type, '2d');
          return {
            fillRect(x, y, width, height) {
              fills.push([this.fillStyle, x, y, width, height]);
            }
          };
        },
        toDataURL(type) {
          assert.equal(type, 'image/png');
          return png;
        }
      };
      canvases.push(canvas);
      return canvas;
    }
  };
  const window = {};
  runInNewContext(source, {window, document}, {
    contextCodeGeneration: {strings: false, wasm: false}
  });
  assert.deepEqual(Object.keys(window), ['AWGQRCode']);
  return {dataURL: window.AWGQRCode.dataURL, canvases};
}

function checkCanvas(canvas, modules) {
  const pixelsPerModule = 8;
  const quietZone = 4;
  const size = (modules + 2 * quietZone) * pixelsPerModule;
  assert.equal(canvas.width, size);
  assert.equal(canvas.height, size);
  const [background, ...rectangles] = canvas.fills;
  assert.deepEqual(background, ['#fff', 0, 0, size, size]);

  const dark = new Set();
  for (const [color, x, y, width, height] of rectangles) {
    assert.equal(color, '#000');
    assert.equal(width, pixelsPerModule);
    assert.equal(height, pixelsPerModule);
    const col = x / pixelsPerModule - quietZone;
    const row = y / pixelsPerModule - quietZone;
    assert.ok(Number.isInteger(col) && col >= 0 && col < modules);
    assert.ok(Number.isInteger(row) && row >= 0 && row < modules);
    dark.add(row * modules + col);
  }
  assert.equal(dark.size, rectangles.length);
  assert.ok(dark.has(0));
  assert.ok(dark.has(modules - 1));
  assert.ok(dark.has((modules - 1) * modules));

  // The format bits next to the top-left finder give the error correction level.
  const formatRows = [0, 1, 2, 3, 4, 5, 7, 8, ...Array.from({length: 7}, (_, i) => modules - 7 + i)];
  const format = formatRows.reduce((bits, row, i) => bits | (Number(dark.has(row * modules + 8)) << i), 0);
  const levelLFormats = [0x77c4, 0x72f3, 0x7daa, 0x789d, 0x662f, 0x6318, 0x6c41, 0x6976];
  assert.ok(levelLFormats.includes(format), 'QR format encodes error correction level L');
  return dark;
}

test('one synchronous PNG is rendered with a four-module quiet zone at both size limits', () => {
  const {dataURL, canvases} = browser();
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';
  assert.equal(dataURL('_'), png);
  assert.equal(dataURL(alphabet.repeat(19).slice(0, 1200)), png);
  assert.equal(canvases.length, 2);
  checkCanvas(canvases[0], 21);
  checkCanvas(canvases[1], 117);
});

test('different ASCII payloads draw different QR matrices', () => {
  const {dataURL, canvases} = browser();
  dataURL('mock_profile-0');
  dataURL('mock_profile-1');
  assert.notDeepEqual(checkCanvas(canvases[0], 21), checkCanvas(canvases[1], 21));
});

test('invalid input is rejected before creating a canvas', () => {
  const {dataURL, canvases} = browser();
  for (const invalid of [undefined, 123, '', 'é', '.', 'a\n', 'x y', 'x=', 'a'.repeat(1201)]) {
    assert.throws(() => dataURL(invalid), {name: 'RangeError'});
  }
  assert.equal(canvases.length, 0);
});
