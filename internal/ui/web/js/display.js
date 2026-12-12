import { t } from './i18n.js';

// Map a click through object-fit: contain, including portrait screenshots in a wide frame.
export function displayTap(rect, width, height, clientX, clientY) {
  if (width <= 0 || height <= 0 || rect.width <= 0 || rect.height <= 0) return null;
  const scale = Math.min(rect.width / width, rect.height / height);
  const shownWidth = width * scale, shownHeight = height * scale;
  const x = (clientX - rect.left - (rect.width - shownWidth) / 2) / shownWidth;
  const y = (clientY - rect.top - (rect.height - shownHeight) / 2) / shownHeight;
  if (x < 0 || x > 1 || y < 0 || y > 1) return null;
  return { type: 'tap', x: Math.round(x * (width - 1)), y: Math.round(y * (height - 1)) };
}

// ImageData uses tight rows and ignores transforms. Stage rotated frames on a
// second canvas so drawImage can apply the same orientation as the PNG path.
export function paintFrame(canvas, source, headers, data) {
  const width = Number(headers.get('X-Shot-Width'));
  const height = Number(headers.get('X-Shot-Height'));
  const stride = Number(headers.get('X-Shot-Stride'));
  const rotation = Number(headers.get('X-Shot-Rotation') ?? NaN);
  if (![width, height, stride].every(Number.isSafeInteger) || width <= 0 || height <= 0
      || stride < width * 4 || stride * height !== data.byteLength || ![0, 90, 180, 270].includes(rotation)) {
    throw new Error(t('画面的像素数据不完整'));
  }
  const raw = new Uint8ClampedArray(data);
  const rowBytes = width * 4;
  let pixels = raw;
  if (stride !== rowBytes) {
    pixels = new Uint8ClampedArray(rowBytes * height);
    for (let y = 0; y < height; y++) {
      pixels.set(raw.subarray(y * stride, y * stride + rowBytes), y * rowBytes);
    }
  }
  // The emulator's canvas is opaque, regardless of the alpha in shared memory.
  for (let a = 3; a < pixels.length; a += 4) pixels[a] = 255;
  const image = new ImageData(pixels, width, height);
  const sideways = rotation === 90 || rotation === 270;
  const displayWidth = sideways ? height : width;
  const displayHeight = sideways ? width : height;
  if (canvas.width !== displayWidth) canvas.width = displayWidth;
  if (canvas.height !== displayHeight) canvas.height = displayHeight;
  const g = canvas.getContext('2d', { alpha: false });
  if (rotation === 0) {
    g.putImageData(image, 0, 0);
    return;
  }
  if (source.width !== width) source.width = width;
  if (source.height !== height) source.height = height;
  source.getContext('2d', { alpha: false }).putImageData(image, 0, 0);
  switch (rotation) {
    case 90: g.setTransform(0, -1, 1, 0, 0, width); break;
    case 180: g.setTransform(-1, 0, 0, -1, width, height); break;
    case 270: g.setTransform(0, 1, -1, 0, height, 0); break;
  }
  g.drawImage(source, 0, 0);
}
