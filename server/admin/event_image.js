// Image picker for the event editors and the marker preview on review pages.
// The server crops the real thumbnail; this only previews it.

const ACCEPTED = ['image/jpeg', 'image/png', 'image/gif', 'image/webp'];
const MIN_SIDE = 256;
const FOCUS_MAX = 1000;
// Scaled down before uploading, to stay well below the server's 5 MB limit.
const MAX_SIDE = 2560;
const MAX_BYTES = 3.5 * 1024 * 1024;
const MARKER_PX = 64;
// Width / height of the image on an Infoscreen slide, by layout.
const SLIDE_ASPECT = { large: 922 / 1080, small: 384 / 1080 };

// drawMarker draws the crop like NavigaTUM's markers: a circle with a white ring.
export function drawMarker(canvas, img, focus) {
  const ratio = window.devicePixelRatio || 1;
  canvas.width = canvas.height = Math.round(MARKER_PX * ratio);
  const ctx = canvas.getContext('2d');
  if (!ctx || !img.naturalWidth) {
    return;
  }
  ctx.scale(ratio, ratio);
  const w = img.naturalWidth;
  const h = img.naturalHeight;
  const side = Math.min(w, h);
  const sx = Math.floor(((w - side) * focus) / FOCUS_MAX);
  const sy = Math.floor(((h - side) * focus) / FOCUS_MAX);
  const r = MARKER_PX / 2;
  ctx.save();
  ctx.beginPath();
  ctx.arc(r, r, r - 2, 0, Math.PI * 2);
  ctx.clip();
  ctx.drawImage(img, sx, sy, side, side, 0, 0, MARKER_PX, MARKER_PX);
  ctx.restore();
  ctx.beginPath();
  ctx.arc(r, r, r - 2, 0, Math.PI * 2);
  ctx.strokeStyle = '#ffffff';
  ctx.lineWidth = 3;
  ctx.stroke();
}

export function focusValue(raw) {
  const value = Number.parseInt(raw, 10);
  return Number.isFinite(value) ? Math.min(Math.max(value, 0), FOCUS_MAX) : FOCUS_MAX / 2;
}

// Read-only previews on the moderation page.
for (const img of document.querySelectorAll('img[data-slide-focus]')) {
  const percent = (focusValue(img.dataset.slideFocus) * 100) / FOCUS_MAX;
  img.style.objectPosition = `${percent}% ${percent}%`;
}
for (const canvas of document.querySelectorAll('canvas[data-image-marker][data-image-src]')) {
  const img = new Image();
  img.addEventListener('load', () => drawMarker(canvas, img, focusValue(canvas.dataset.imageFocus)));
  img.src = canvas.dataset.imageSrc;
}

// prepareUpload returns the blob to upload, or throws an Error to show in the editor.
async function prepareUpload(file) {
  if (!ACCEPTED.includes(file.type)) {
    throw new Error('Choose a JPEG, PNG, GIF or WebP image.');
  }
  let bitmap;
  try {
    bitmap = await createImageBitmap(file);
  } catch {
    throw new Error('This image could not be read. Choose another file.');
  }
  const { width, height } = bitmap;
  if (Math.min(width, height) < MIN_SIDE) {
    bitmap.close();
    throw new Error(`Choose an image at least ${MIN_SIDE} pixels on its shorter side; this one is ${width} × ${height}.`);
  }
  const scale = Math.min(1, MAX_SIDE / Math.max(width, height));
  if (scale === 1 && file.size <= MAX_BYTES) {
    bitmap.close();
    return file;
  }
  const canvas = document.createElement('canvas');
  canvas.width = Math.round(width * scale);
  canvas.height = Math.round(height * scale);
  const ctx = canvas.getContext('2d');
  // JPEG has no transparency; match the server, which flattens onto white.
  ctx.fillStyle = '#ffffff';
  ctx.fillRect(0, 0, canvas.width, canvas.height);
  ctx.drawImage(bitmap, 0, 0, canvas.width, canvas.height);
  bitmap.close();
  const blob = await new Promise((resolve) => canvas.toBlob(resolve, 'image/jpeg', 0.9));
  if (!blob) {
    throw new Error('This image could not be read. Choose another file.');
  }
  return blob;
}

// setupCrop lets people choose what a map marker or an Infoscreen slide shows
// of the event image: a frame over the image, in step with a slider.
function setupCrop(root) {
  const form = root.closest('form');
  const stage = root.querySelector('[data-crop-stage]');
  const img = stage.querySelector('img');
  const frame = root.querySelector('[data-crop-frame]');
  const focusInput = root.querySelector('[data-crop-focus]');
  const layoutSelect = root.querySelector('[data-crop-layout]');
  const marker = root.querySelector('[data-image-marker]');

  // The largest frame that fits, and how far it can move in each direction.
  function fit(w, h) {
    const aspect = layoutSelect ? SLIDE_ASPECT[layoutSelect.value] : 1;
    const width = Math.min(w, h * aspect);
    const height = width / aspect;
    return { width, height, spareX: w - width, spareY: h - height };
  }

  function layout() {
    const w = img.clientWidth;
    const h = img.clientHeight;
    frame.hidden = !w;
    if (frame.hidden) {
      return;
    }
    const { width, height, spareX, spareY } = fit(w, h);
    const focus = focusValue(focusInput.value);
    frame.style.width = `${width}px`;
    frame.style.height = `${height}px`;
    frame.style.left = `${(spareX * focus) / FOCUS_MAX}px`;
    frame.style.top = `${(spareY * focus) / FOCUS_MAX}px`;
    if (marker) {
      drawMarker(marker, img, focus);
    }
  }

  function sync() {
    const hasImage = Boolean(img.getAttribute('src'));
    const empty = root.querySelector('[data-crop-empty]');
    if (empty) {
      empty.hidden = hasImage;
    }
    root.querySelector('[data-crop-editor]').hidden = !hasImage;
    const textOnly = Boolean(layoutSelect) && !layoutSelect.value;
    stage.hidden = textOnly;
    // An image that already has the frame's shape has nothing to crop. The
    // hidden slider still submits.
    const { spareX, spareY } = fit(img.naturalWidth, img.naturalHeight);
    root.querySelector('[data-crop-field]').hidden = textOnly || (img.naturalWidth > 0 && Math.max(spareX, spareY) < 1);
    layout();
  }

  // Drag the frame, or click where it should be centred.
  function moveFrame(event) {
    const rect = img.getBoundingClientRect();
    const { width, height, spareX, spareY } = fit(rect.width, rect.height);
    const horizontal = spareX > spareY;
    const spare = horizontal ? spareX : spareY;
    if (spare < 1) {
      return;
    }
    const start = horizontal ? event.clientX - rect.left - width / 2 : event.clientY - rect.top - height / 2;
    focusInput.value = String(Math.round(Math.min(Math.max(start / spare, 0), 1) * FOCUS_MAX));
    focusInput.dispatchEvent(new Event('input', { bubbles: true }));
  }
  stage.addEventListener('pointerdown', (event) => {
    if (frame.hidden || event.button !== 0) {
      return;
    }
    event.preventDefault();
    stage.setPointerCapture(event.pointerId);
    moveFrame(event);
  });
  stage.addEventListener('pointermove', (event) => {
    if (stage.hasPointerCapture(event.pointerId)) {
      moveFrame(event);
    }
  });

  // Follow the image picker. The admin's Infoscreen form has none: it sends the saved event.
  const ref = form.querySelector('[data-image-ref]');
  if (ref) {
    form.addEventListener('input', () => {
      const src = ref.value ? encodeURI(`/files/${ref.value}`) : '';
      if (src === (img.getAttribute('src') || '')) {
        return;
      }
      if (src) {
        img.src = src;
      } else {
        img.removeAttribute('src');
      }
      focusInput.value = String(FOCUS_MAX / 2);
      sync();
    });
  }
  focusInput.addEventListener('input', layout);
  layoutSelect?.addEventListener('change', sync);
  img.addEventListener('load', sync);
  new ResizeObserver(layout).observe(img);
  sync();
}

function setupEditor(root) {
  const form = root.closest('form');
  const ref = root.querySelector('[data-image-ref]');
  const fileInput = root.querySelector('[data-image-file]');
  const drop = root.querySelector('[data-image-drop]');
  const editor = root.querySelector('[data-image-editor]');
  const full = root.querySelector('[data-image-full]');
  const actions = root.querySelector('[data-image-actions]');
  const status = root.querySelector('[data-image-status]');
  const author = form.querySelector('#image_author');
  const details = root.querySelector('[data-image-details]');
  let uploading = false;

  // The editor lists this message while the credit is missing.
  function checkAuthor() {
    author.setCustomValidity(ref.value && !uploading && !author.value.trim()
      ? 'Credit the author of the image, for example the club or photographer.' : '');
  }

  function setUploading(value) {
    uploading = value;
    if (value) {
      form.dataset.uploading = '1';
    } else {
      delete form.dataset.uploading;
    }
  }

  function showStatus(message, warning) {
    status.textContent = message;
    status.classList.toggle('notice-warning', Boolean(warning));
    status.hidden = !message;
  }

  // Values set from script fire no event, so tell the live preview.
  function changed() {
    ref.dispatchEvent(new Event('input', { bubbles: true }));
  }

  function sync() {
    const hasImage = ref.value !== '' || uploading;
    const uploaded = ref.value !== '' && !uploading;
    drop.hidden = hasImage;
    editor.hidden = !hasImage;
    actions.hidden = !hasImage || uploading;
    details.hidden = !uploaded;
    author.required = uploaded;
    checkAuthor();
  }

  async function upload(file) {
    if (!file || uploading) {
      return;
    }
    showStatus('', false);
    let blob;
    try {
      blob = await prepareUpload(file);
    } catch (err) {
      showStatus(err.message, true);
      return;
    }
    const previous = full.getAttribute('src');
    const local = URL.createObjectURL(blob);
    setUploading(true);
    // encodeURI keeps a blob: URL as is and tells code scanning it is a URL.
    full.src = encodeURI(local);
    sync();
    changed();
    showStatus('Uploading image…', false);
    const body = new FormData();
    body.append('csrf', form.elements.csrf.value);
    body.append('image', blob, file.name);
    let result;
    try {
      const response = await fetch(form.dataset.imageUpload, {
        method: 'POST',
        body,
        credentials: 'same-origin',
        headers: { Accept: 'application/json' },
      });
      result = await response.json().catch(() => ({}));
      if (!response.ok) {
        throw new Error(result.error || 'The upload failed. Try again.');
      }
    } catch (err) {
      setUploading(false);
      URL.revokeObjectURL(local);
      if (previous) {
        full.src = previous;
      } else {
        full.removeAttribute('src');
      }
      sync();
      changed();
      showStatus(err instanceof TypeError ? 'The upload failed. Check your connection and try again.' : err.message, true);
      return;
    }
    setUploading(false);
    ref.value = result.image;
    full.addEventListener('load', () => URL.revokeObjectURL(local), { once: true });
    full.src = result.url;
    sync();
    changed();
    showStatus(author.value.trim() ? 'Image uploaded.' : 'Image uploaded. Add the image credit.', false);
  }

  author.addEventListener('input', () => {
    checkAuthor();
    if (!status.classList.contains('notice-warning')) {
      showStatus('', false);
    }
  });

  function choose() {
    fileInput.click();
  }

  drop.hidden = false;
  drop.addEventListener('click', choose);
  root.querySelector('[data-image-replace]').addEventListener('click', choose);
  root.querySelector('[data-image-remove]').addEventListener('click', () => {
    ref.value = '';
    full.removeAttribute('src');
    showStatus('', false);
    sync();
    changed();
    drop.focus();
  });
  fileInput.addEventListener('change', () => {
    upload(fileInput.files[0]);
    fileInput.value = '';
  });

  root.addEventListener('dragover', (event) => {
    if (event.dataTransfer && event.dataTransfer.types.includes('Files')) {
      event.preventDefault();
      root.classList.add('is-dragging');
    }
  });
  root.addEventListener('dragleave', (event) => {
    if (!root.contains(event.relatedTarget)) {
      root.classList.remove('is-dragging');
    }
  });
  root.addEventListener('drop', (event) => {
    if (event.dataTransfer && event.dataTransfer.files.length) {
      event.preventDefault();
      root.classList.remove('is-dragging');
      upload(event.dataTransfer.files[0]);
    }
  });

  sync();
  changed();
}

for (const root of document.querySelectorAll('[data-event-image]')) {
  setupEditor(root);
}
for (const root of document.querySelectorAll('[data-crop]')) {
  setupCrop(root);
}
