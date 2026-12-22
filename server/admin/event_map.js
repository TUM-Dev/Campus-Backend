// Pin picker for the event editors and the read-only pin map on the review page.
// The coordinates field stays the source of truth, so the form works without WebGL.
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

const containers = document.querySelectorAll('[data-pin-map]');
if (containers.length > 0) {
  try {
    const maplibregl = await loadMapLibre();
    for (const container of containers) {
      setup(maplibregl, container);
    }
  } catch {
    for (const container of containers) {
      fail(container, UNAVAILABLE);
    }
  }
}
