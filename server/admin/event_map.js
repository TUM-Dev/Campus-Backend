// Pin picker for the event editors and the read-only pin map on the review page.
// The coordinates field stays the source of truth, so the form works without WebGL.
import { drawMarker, focusValue } from '/event-image.js';

const MAPLIBRE = document.querySelector('script[data-maplibre]').dataset.maplibre;
const STYLE_URL = 'https://nav.tum.de/martin/style/navigatum-basemap.json';
// TUM main campus
const CAMPUS = [11.56735, 48.14903];

// Mirrors parsePin in event_editor.go.
function parsePin(raw) {
  const parts = raw.trim().split(/[\s,;]+/).filter(Boolean);
  if (parts.length !== 2) {
    return null;
  }
  const lat = Number(parts[0]);
  const lon = Number(parts[1]);
  if (!(lat >= -90 && lat <= 90) || !(lon >= -180 && lon <= 180)) {
    return null;
  }
  return [lon, lat];
}

function formatPin([lon, lat]) {
  return `${lat.toFixed(6)}, ${lon.toFixed(6)}`;
}

function loadMapLibre() {
  const css = document.createElement('link');
  css.rel = 'stylesheet';
  css.href = `${MAPLIBRE}maplibre-gl.css`;
  document.head.append(css);
  return import(`${MAPLIBRE}maplibre-gl.mjs`);
}

const UNAVAILABLE = 'The map could not be loaded. Enter the coordinates instead.';

function fail(container, message) {
  container.hidden = true;
  const status = container.closest('.event-pin')?.querySelector('[data-pin-status]');
  if (status) {
    status.textContent = message;
    status.hidden = false;
  }
}

function setup(maplibregl, container) {
  const field = container.closest('.event-pin');
  const input = container.dataset.pinMap ? document.getElementById(container.dataset.pinMap) : null;
  const clear = field && field.querySelector('[data-pin-clear]');
  const hint = container.querySelector('[data-pin-hint]');
  const initial = parsePin(input ? input.value : container.dataset.pin || '');

  container.hidden = false;
  let map;
  try {
    map = new maplibregl.Map({
      container,
      style: STYLE_URL,
      center: initial || CAMPUS,
      zoom: initial ? 17 : 15,
      // Scrolling the form must not zoom the map; Ctrl or two fingers do.
      cooperativeGestures: true,
      attributionControl: { compact: true },
    });
  } catch {
    fail(container, 'The map needs WebGL, which this browser does not offer. Enter the coordinates instead.');
    return;
  }
  let loaded = false;
  map.once('load', () => {
    loaded = true;
  });
  map.on('error', () => {
    if (!loaded) {
      map.remove();
      fail(container, UNAVAILABLE);
    }
  });
  map.addControl(new maplibregl.NavigationControl({ showCompass: false }), 'top-left');

  const color = getComputedStyle(document.documentElement).getPropertyValue('--map-pin').trim();
  const marker = new maplibregl.Marker({ color, draggable: Boolean(input) });
  let placed = false;
  function show(pin) {
    marker.setLngLat(pin);
    if (!placed) {
      marker.addTo(map);
      placed = true;
    }
    sync();
  }
  function hide() {
    marker.remove();
    placed = false;
    sync();
  }
  function sync() {
    if (hint) {
      hint.hidden = placed;
    }
    if (clear) {
      clear.hidden = !placed && !(input && input.value.trim());
    }
  }
  if (initial) {
    show(initial);
  }
  sync();
  if (!input) {
    return;
  }

  map.addControl(new maplibregl.GeolocateControl({
    positionOptions: { enableHighAccuracy: true },
    trackUserLocation: false,
  }), 'top-right');

  // The live preview listens for input events.
  function write(pin) {
    input.value = formatPin(pin);
    input.dispatchEvent(new Event('input', { bubbles: true }));
  }
  map.on('click', (e) => {
    const pin = [e.lngLat.lng, e.lngLat.lat];
    show(pin);
    write(pin);
  });
  marker.on('dragend', () => {
    const { lng, lat } = marker.getLngLat();
    write([lng, lat]);
  });
  input.addEventListener('input', sync);
  input.addEventListener('change', () => {
    const pin = parsePin(input.value);
    if (pin) {
      input.value = formatPin(pin);
      show(pin);
      map.easeTo({ center: pin, zoom: Math.max(map.getZoom(), 16) });
    } else if (!input.value.trim()) {
      hide();
    }
  });
  if (clear) {
    clear.addEventListener('click', () => {
      input.value = '';
      hide();
      input.dispatchEvent(new Event('input', { bubbles: true }));
      input.focus();
    });
  }
}

// The editor lists this message while the coordinates cannot be read.
function checkPin(input) {
  const value = input.value.trim();
  input.setCustomValidity(value && !parsePin(value)
    ? 'Place the map pin again, or enter coordinates as latitude, longitude.' : '');
}

// Choosing a location used before places the pin of the latest event there,
// unless a pin is already placed.
function setupPinSuggestion(input) {
  const location = document.getElementById('location');
  const list = document.getElementById('locations');
  const note = input.closest('.event-pin')?.querySelector('[data-pin-note]');
  if (!location || !list || !note) {
    return;
  }
  let suggested = '';
  function suggest(event) {
    // Typing fires input on every key; a picked suggestion replaces the text.
    if (event.type === 'input' && event.inputType && event.inputType !== 'insertReplacementText') {
      return;
    }
    const name = location.value.trim();
    const option = Array.from(list.options).find((o) => o.value === name && o.dataset.pin);
    if (!option || input.value.trim()) {
      return;
    }
    input.value = option.dataset.pin;
    suggested = input.value;
    input.dispatchEvent(new Event('change', { bubbles: true }));
    input.dispatchEvent(new Event('input', { bubbles: true }));
    note.textContent = `Placed the pin where the last event at “${name}” was. Move or remove it if this event is elsewhere.`;
    note.hidden = false;
  }
  location.addEventListener('input', suggest);
  location.addEventListener('change', suggest);
  input.addEventListener('input', () => {
    if (input.value !== suggested) {
      note.hidden = true;
    }
  });
}

const pinInput = document.getElementById('pin');
if (pinInput) {
  pinInput.addEventListener('input', () => checkPin(pinInput));
  pinInput.addEventListener('change', () => checkPin(pinInput));
  setupPinSuggestion(pinInput);
  // Also tells the editor the initial state.
  pinInput.dispatchEvent(new Event('input', { bubbles: true }));
}

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

// formatRange writes the date line of NavigaTUM's popup from Europe/Berlin
// form values, such as "15 Jun, 16:00-23:00".
function formatRange(startDate, startTime, endDate, endTime) {
  const day = (iso) => {
    const [, month, date] = iso.split('-').map(Number);
    return `${date} ${MONTHS[month - 1]}`;
  };
  if (!endDate || endDate === startDate) {
    return `${day(startDate)}, ${startTime}-${endTime}`;
  }
  return `${day(startDate)}, ${startTime} - ${day(endDate)}, ${endTime}`;
}

// setupMapPreview shows the event as NavigaTUM will, which lists only events
// with a pin, an image and an end time. The form lists what is missing.
// Below 900px the preview sits above the form, so it starts closed and loads
// the map once opened.
function setupMapPreview(loadMaps, section) {
  section.open = matchMedia('(min-width: 901px)').matches;
  const form = section.closest('.event-editor').querySelector('form');
  const toggle = form.elements.navigatum;
  const notice = form.querySelector('[data-navigatum-missing]');
  const readiness = section.querySelector('[data-map-readiness]');
  const frame = section.querySelector('[data-map-preview-frame]');
  const value = (id) => (document.getElementById(id)?.value || '').trim();
  const ref = form.querySelector('[data-image-ref]');
  const canvas = document.createElement('canvas');
  canvas.className = 'event-map-marker';
  const photo = new Image();
  photo.addEventListener('load', () => drawMarker(canvas, photo, focusValue(value('image_focus'))));
  const card = document.createElement('article');
  card.className = 'event-map-card';
  card.hidden = true;
  frame.append(card);
  let map;
  let marker;
  let pin;
  let failed = false;

  function place() {
    if (!map || !pin) {
      return;
    }
    const { x, y } = map.project(pin);
    card.style.left = `${x}px`;
    card.style.top = `${y}px`;
  }

  function renderCard() {
    const title = value('title') || value('title_en');
    const description = value('description') || value('description_en');
    const author = value('image_author');
    const figure = document.createElement('figure');
    const img = document.createElement('img');
    img.alt = '';
    img.src = `/files/${encodeURI(ref.value)}`;
    figure.append(img);
    if (author) {
      const caption = document.createElement('figcaption');
      caption.textContent = `Photo: ${author} • CC BY 4.0`;
      figure.append(caption);
    }
    const body = document.createElement('div');
    body.className = 'event-map-card-body';
    const header = document.createElement('header');
    const heading = document.createElement('h4');
    heading.textContent = title || 'Untitled event';
    const badge = document.createElement('span');
    badge.className = 'badge';
    badge.textContent = 'Starting soon';
    header.append(heading, badge);
    const time = document.createElement('time');
    time.textContent = formatRange(value('start_date'), value('start_time'), value('end_date'), value('end_time'));
    body.append(header, time);
    if (description) {
      const text = document.createElement('p');
      text.textContent = description;
      body.append(text);
    }
    const organizer = value('organizer') || value('organizer_en');
    if (organizer) {
      const org = document.createElement('p');
      org.className = 'event-map-card-org';
      org.textContent = organizer;
      body.append(org);
    }
    card.replaceChildren(figure, body);
  }

  async function update() {
    pin = parsePin(value('pin'));
    const missing = [];
    if (!pin) {
      missing.push('a map pin');
    }
    if (!ref.value) {
      missing.push('an image');
    }
    if (!value('end_time') || !value('start_time')) {
      missing.push('an end time');
    }
    notice.hidden = missing.length === 0;
    notice.textContent = `NavigaTUM does not show this event yet. Still missing: ${missing.join(', ')}.`;
    section.hidden = !toggle.checked || missing.length > 0;
    if (section.hidden) {
      return;
    }
    if (failed) {
      frame.hidden = true;
      readiness.textContent = 'The campus map preview could not be loaded.';
      return;
    }
    readiness.textContent = 'This is how the event appears on NavigaTUM: a photo marker with its popup.';
    frame.hidden = false;
    if (!section.open) {
      return;
    }
    renderCard();
    const src = `/files/${encodeURI(ref.value)}`;
    if (photo.getAttribute('src') !== src) {
      photo.src = src;
    } else if (photo.complete) {
      drawMarker(canvas, photo, focusValue(value('image_focus')));
    }
    if (!map) {
      try {
        const maplibregl = await loadMaps();
        // Another update may have created the map while MapLibre loaded.
        if (map) {
          return update();
        }
        map = new maplibregl.Map({
          container: frame.querySelector('[data-map-preview-map]'),
          style: STYLE_URL, center: pin, zoom: 17, interactive: false,
          attributionControl: { compact: true },
        });
        // Leave room above the marker for the popup, like NavigaTUM.
        map.setPadding({ top: 300, bottom: 0, left: 0, right: 0 });
        marker = new maplibregl.Marker({ element: canvas, anchor: 'center' }).setLngLat(pin).addTo(map);
        map.on('move', place);
        map.on('resize', place);
        map.once('load', () => {
          card.hidden = false;
          place();
        });
      } catch {
        failed = true;
        update();
        return;
      }
    }
    map.setCenter(pin);
    marker.setLngLat(pin);
    place();
  }

  let queued = false;
  function schedule() {
    if (!queued) {
      queued = true;
      requestAnimationFrame(() => {
        queued = false;
        update();
      });
    }
  }
  form.addEventListener('input', schedule);
  form.addEventListener('change', schedule);
  section.addEventListener('toggle', schedule);
  schedule();
}

let mapLibre;
function loadOnce() {
  mapLibre ||= loadMapLibre();
  return mapLibre;
}

for (const section of document.querySelectorAll('[data-map-preview]')) {
  setupMapPreview(loadOnce, section);
}

const containers = document.querySelectorAll('[data-pin-map]');
if (containers.length > 0) {
  try {
    const maplibregl = await loadOnce();
    for (const container of containers) {
      setup(maplibregl, container);
    }
  } catch {
    for (const container of containers) {
      fail(container, UNAVAILABLE);
    }
  }
}
