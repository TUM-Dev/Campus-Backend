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

// setupCropper keeps a frame over the image in step with its focus slider and
// lets people drag it. aspect returns the frame's width / height, or 0 to hide it.
function setupCropper(crop, focusInput, aspect, onLayout) {
  const full = crop.querySelector('[data-image-full]');
  const frame = crop.querySelector('[data-image-frame]');

  // The largest frame that fits, and how far it can move in each direction.
  function fit(w, h) {
    const width = Math.min(w, h * aspect());
    const height = width / aspect();
    return { width, height, spareX: w - width, spareY: h - height };
  }

  function layout() {
    const w = full.clientWidth;
    const h = full.clientHeight;
    frame.hidden = !w || !aspect();
    if (frame.hidden) {
      return;
    }
    const { width, height, spareX, spareY } = fit(w, h);
    const focus = focusValue(focusInput.value);
    frame.style.width = `${width}px`;
    frame.style.height = `${height}px`;
    frame.style.left = `${(spareX * focus) / FOCUS_MAX}px`;
    frame.style.top = `${(spareY * focus) / FOCUS_MAX}px`;
    onLayout?.(focus);
  }

  // Drag the frame, or click where it should be centred.
  function moveFrame(event) {
    const rect = full.getBoundingClientRect();
    const { width, height, spareX, spareY } = fit(rect.width, rect.height);
    const horizontal = spareX > spareY;
    const spare = horizontal ? spareX : spareY;
    if (spare < 1) {
      return;
    }
    const start = horizontal ? event.clientX - rect.left - width / 2 : event.clientY - rect.top - height / 2;
    focusInput.value = String(Math.round(Math.min(Math.max(start / spare, 0), 1) * FOCUS_MAX));
    layout();
    focusInput.dispatchEvent(new Event('input', { bubbles: true }));
  }
  crop.addEventListener('pointerdown', (event) => {
    if (frame.hidden || event.button !== 0) {
      return;
    }
    event.preventDefault();
    crop.setPointerCapture(event.pointerId);
    moveFrame(event);
  });
  crop.addEventListener('pointermove', (event) => {
    if (crop.hasPointerCapture(event.pointerId)) {
      moveFrame(event);
    }
  });
  focusInput.addEventListener('input', layout);
  new ResizeObserver(layout).observe(full);

  return {
    layout,
    // An image that already has the frame's shape has nothing to crop.
    croppable() {
      const { spareX, spareY } = fit(full.naturalWidth, full.naturalHeight);
      return Math.max(spareX, spareY) >= 1;
    },
  };
}

function setupEditor(root) {
  const form = root.closest('form');
  const ref = root.querySelector('[data-image-ref]');
  const fileInput = root.querySelector('[data-image-file]');
  const drop = root.querySelector('[data-image-drop]');
  const editor = root.querySelector('[data-image-editor]');
  const full = root.querySelector('[data-image-full]');
  const marker = root.querySelector('[data-image-marker]');
  const actions = root.querySelector('[data-image-actions]');
  const status = root.querySelector('[data-image-status]');
  const focusInput = form.querySelector('#image_focus');
  const focusField = focusInput.closest('.form-field');
  const author = form.querySelector('#image_author');
  const details = root.querySelectorAll('[data-image-details]');
  let uploading = false;
  const cropper = setupCropper(
    root.querySelector('[data-image-crop]'),
    focusInput,
    () => (ref.value && !uploading ? 1 : 0),
    (focus) => drawMarker(marker, full, focus),
  );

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
    for (const el of details) {
      el.hidden = !uploaded;
    }
    author.required = uploaded;
    checkAuthor();
    // The hidden slider still submits.
    if (uploaded && full.naturalWidth && !cropper.croppable()) {
      focusField.hidden = true;
    }
    cropper.layout();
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
    focusInput.value = String(FOCUS_MAX / 2);
    full.addEventListener('load', () => URL.revokeObjectURL(local), { once: true });
    full.src = result.url;
    sync();
    changed();
    showStatus(author.value.trim() ? 'Image uploaded.' : 'Image uploaded. Add the image credit below.', false);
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

  full.addEventListener('load', sync);

  sync();
  changed();
}

// setupSlide crops the event image for the Infoscreen slide.
function setupSlide(root) {
  const form = root.closest('form');
  const layoutSelect = form.querySelector('#infoscreen_slide');
  const focusInput = form.querySelector('#infoscreen_slide_focus');
  const crop = root.querySelector('[data-image-crop]');
  const full = root.querySelector('[data-image-full]');
  const cropper = setupCropper(crop, focusInput, () => SLIDE_ASPECT[layoutSelect.value] || 0);

  function sync() {
    const hasImage = Boolean(full.getAttribute('src'));
    root.querySelector('[data-slide-empty]').hidden = hasImage;
    layoutSelect.closest('.form-field').hidden = !hasImage;
    crop.hidden = !hasImage || !layoutSelect.value;
    focusInput.closest('.form-field').hidden = crop.hidden || (full.naturalWidth > 0 && !cropper.croppable());
    cropper.layout();
  }

  // Follow the image picker. The admin form has none: it sends the saved event.
  const ref = form.querySelector('[data-image-ref]');
  if (ref) {
    form.addEventListener('input', () => {
      const src = ref.value ? encodeURI(`/files/${ref.value}`) : '';
      if (src === (full.getAttribute('src') || '')) {
        return;
      }
      if (src) {
        full.src = src;
      } else {
        full.removeAttribute('src');
      }
      focusInput.value = String(FOCUS_MAX / 2);
      sync();
    });
  }
  layoutSelect.addEventListener('change', sync);
  full.addEventListener('load', sync);
  sync();
}

for (const root of document.querySelectorAll('[data-event-image]')) {
  setupEditor(root);
}
for (const root of document.querySelectorAll('[data-slide]')) {
  setupSlide(root);
}
