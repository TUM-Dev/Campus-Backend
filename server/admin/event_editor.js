(() => {
  'use strict';

  const form = document.querySelector('.event-editor form');
  const preview = document.querySelector('[data-live-preview]');
  if (!form || !preview) {
    return;
  }

  for (const el of document.querySelectorAll('[data-fallback-preview]')) {
    el.hidden = true;
  }

  // Fields of a place the event is not published to are neither checked nor
  // sent. The stylesheet hides them.
  for (const toggle of document.querySelectorAll('[data-publish-toggle]')) {
    const options = toggle.closest('.event-publish').querySelector('[data-publish-options]');
    const sync = () => {
      options.disabled = !toggle.checked;
    };
    toggle.addEventListener('input', sync);
    sync();
  }

  for (const group of document.querySelectorAll('.event-publish .checkbox-group')) {
    const campuses = Array.from(group.querySelectorAll('input'));
    const check = () => {
      campuses[0].setCustomValidity(campuses.some((el) => el.checked) ? '' : 'Choose at least one Infoscreen campus.');
    };
    group.addEventListener('input', check);
    check();
  }

  const imageRef = form.querySelector('[data-image-ref]');

  function imageSrc() {
    const ref = imageRef ? imageRef.value : '';
    return ref ? '/files/' + ref.split('/').map(encodeURIComponent).join('/') : '';
  }

  const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
  const DAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
  const CANONICAL_TIME = /^([01]\d|2[0-3]):[0-5]\d$/;

  function fieldValue(id) {
    const el = document.getElementById(id);
    return el ? el.value.trim() : '';
  }

  function isDigits(s) {
    return /^\d+$/.test(s);
  }

  function normalizeClock(raw) {
    const trimmed = raw.trim();
    if (!trimmed) {
      return '';
    }
    let lower = trimmed.toLowerCase();
    let meridiem = '';
    if (lower.endsWith('am')) {
      meridiem = 'am';
      lower = lower.slice(0, -2).trim();
    } else if (lower.endsWith('pm')) {
      meridiem = 'pm';
      lower = lower.slice(0, -2).trim();
    }

    let hourStr = '';
    let minStr = '';
    if (lower.includes(':')) {
      const parts = lower.split(':');
      if (parts.length !== 2 || parts[1].length !== 2 || parts[0].length < 1 || parts[0].length > 2) {
        return trimmed;
      }
      [hourStr, minStr] = parts;
    } else if (lower.includes('.')) {
      const parts = lower.split('.');
      if (parts.length !== 2 || parts[1].length !== 2 || parts[0].length < 1 || parts[0].length > 2) {
        return trimmed;
      }
      [hourStr, minStr] = parts;
    } else if (lower.length === 1 || lower.length === 2) {
      hourStr = lower;
      minStr = '00';
    } else if (lower.length === 3) {
      hourStr = lower.slice(0, 1);
      minStr = lower.slice(1);
    } else if (lower.length === 4) {
      hourStr = lower.slice(0, 2);
      minStr = lower.slice(2);
    } else {
      return trimmed;
    }

    if (!isDigits(hourStr) || !isDigits(minStr)) {
      return trimmed;
    }
    let hour = Number(hourStr);
    const minute = Number(minStr);
    if (minute < 0 || minute > 59) {
      return trimmed;
    }
    if (meridiem) {
      if (hour < 1 || hour > 12) {
        return trimmed;
      }
      if (meridiem === 'am' && hour === 12) {
        hour = 0;
      } else if (meridiem === 'pm' && hour !== 12) {
        hour += 12;
      }
    } else if (hour < 0 || hour > 23) {
      return trimmed;
    }
    return `${String(hour).padStart(2, '0')}:${String(minute).padStart(2, '0')}`;
  }

  function formatDateISO(date) {
    const year = date.getUTCFullYear();
    const month = String(date.getUTCMonth() + 1).padStart(2, '0');
    const day = String(date.getUTCDate()).padStart(2, '0');
    return `${year}-${month}-${day}`;
  }

  function addDays(iso, days) {
    const date = parseDate(iso);
    if (!date) {
      return '';
    }
    date.setUTCDate(date.getUTCDate() + days);
    return formatDateISO(date);
  }

  function diffDays(fromISO, toISO) {
    const from = parseDate(fromISO);
    const to = parseDate(toISO);
    if (!from || !to) {
      return null;
    }
    return Math.round((to.getTime() - from.getTime()) / 86400000);
  }

  function todayBerlin() {
    try {
      const formatted = new Intl.DateTimeFormat('en-CA', {
        timeZone: 'Europe/Berlin',
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
      }).format(new Date());
      if (parseDate(formatted)) {
        return formatted;
      }
    } catch {
      // Fall back to local calendar date below.
    }
    const now = new Date();
    return `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}-${String(now.getDate()).padStart(2, '0')}`;
  }

  function computeEnd(startDateStr, startTimeStr, durationMinutes) {
    const [hourStr, minStr] = startTimeStr.split(':');
    const totalMinutes = Number(hourStr) * 60 + Number(minStr) + durationMinutes;
    const dayOffset = Math.floor(totalMinutes / 1440);
    const endMinutes = ((totalMinutes % 1440) + 1440) % 1440;
    const endHour = String(Math.floor(endMinutes / 60)).padStart(2, '0');
    const endMin = String(endMinutes % 60).padStart(2, '0');
    return {
      endDate: dayOffset > 0 && parseDate(startDateStr) ? addDays(startDateStr, dayOffset) : '',
      endTime: `${endHour}:${endMin}`,
    };
  }

  function normalizeLink(raw) {
    const trimmed = raw.trim();
    if (!trimmed || /\s/.test(trimmed)) {
      return trimmed;
    }
    const authority = trimmed.split('/')[0];
    if (!authority.includes(':') && authority.includes('.')) {
      return `https://${trimmed}`;
    }
    return trimmed;
  }

  function parseDate(iso) {
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(iso);
    if (!m) {
      return null;
    }
    const year = Number(m[1]);
    const month = Number(m[2]);
    const day = Number(m[3]);
    const date = new Date(Date.UTC(year, month - 1, day));
    if (
      date.getUTCFullYear() !== year ||
      date.getUTCMonth() !== month - 1 ||
      date.getUTCDate() !== day
    ) {
      return null;
    }
    return date;
  }

  function formatDate(date, withWeekday) {
    const base = `${date.getUTCDate()} ${MONTHS[date.getUTCMonth()]} ${date.getUTCFullYear()}`;
    return withWeekday ? `${DAYS[date.getUTCDay()]}, ${base}` : base;
  }

  function formatWhen(startDateStr, startTime, endDateStr, endTime) {
    const startDate = parseDate(startDateStr);
    if (!startDate) {
      return '';
    }
    let when = formatDate(startDate, true);
    if (startTime) {
      if (!CANONICAL_TIME.test(startTime)) {
        return `${when} (use 24h time like 18:30)`;
      }
      when += ` · ${startTime}`;
    }
    if (endDateStr || endTime) {
      if (!startTime || !endTime) {
        return `${when} (include both start and end times)`;
      }
      if (!CANONICAL_TIME.test(endTime)) {
        return `${when} (use 24h time like 18:30)`;
      }
      const effectiveEndDateStr = endDateStr || startDateStr;
      const endDate = parseDate(effectiveEndDateStr);
      if (!endDate) {
        return `${when} (invalid end date)`;
      }
      const startKey = `${startDateStr} ${startTime}`;
      const endKey = `${effectiveEndDateStr} ${endTime}`;
      if (endKey <= startKey) {
        return `${when} (end must be after start)`;
      }
      when += ' – ';
      if (effectiveEndDateStr !== startDateStr) {
        when += `${formatDate(endDate, false)} · `;
      }
      when += endTime;
    }
    return when;
  }

  function safeHTTPS(raw) {
    if (!raw || raw.length > 512) {
      return '';
    }
    try {
      const u = new URL(raw);
      if (u.protocol === 'https:' && u.hostname && !u.username && !u.password) {
        return raw;
      }
    } catch {
      return '';
    }
    return '';
  }

  function makeElement(tag, className, text) {
    const el = document.createElement(tag);
    if (className) {
      el.className = className;
    }
    if (text !== undefined) {
      el.textContent = text;
    }
    return el;
  }

  function renderLanguageBlock(label, lang, title, organizer, location, description, link) {
    const wrapper = makeElement('div', 'event-info');
    wrapper.appendChild(makeElement('span', 'event-language-label', label));

    const content = document.createElement('div');
    content.lang = lang;
    if (title) {
      content.appendChild(makeElement('h2', '', title));
    }
    if (organizer) {
      content.appendChild(makeElement('div', '', organizer));
    }
    if (location) {
      content.appendChild(makeElement('div', 'muted', location));
    }
    if (description) {
      content.appendChild(makeElement('p', 'event-copy', description));
    }
    if (link) {
      const anchor = makeElement('a', '', `${link} ↗`);
      anchor.href = link;
      anchor.target = '_blank';
      anchor.rel = 'noopener noreferrer';
      content.appendChild(anchor);
    }

    wrapper.appendChild(content);
    return wrapper;
  }

  function renderPreview() {
    const titleDE = fieldValue('title');
    const titleEN = fieldValue('title_en');
    const descDE = fieldValue('description');
    const descEN = fieldValue('description_en');
    const organizer = fieldValue('organizer');
    const location = fieldValue('location');
    const link = safeHTTPS(fieldValue('link'));
    const startDate = fieldValue('start_date');
    const startTime = fieldValue('start_time');
    const endDate = fieldValue('end_date');
    const endTime = fieldValue('end_time');

    const fragment = document.createDocumentFragment();
    if (!titleDE && !titleEN && !startDate) {
      fragment.appendChild(makeElement('p', 'muted', 'Start typing a title and date to preview your event live.'));
      preview.replaceChildren(fragment);
      return;
    }

    const when = formatWhen(startDate, startTime, endDate, endTime);
    if (when) {
      fragment.appendChild(makeElement('p', 'event-when', when));
    }
    const src = imageSrc();
    if (src) {
      const figure = makeElement('figure', 'event-preview-image', '');
      const img = document.createElement('img');
      img.src = src;
      img.alt = '';
      img.setAttribute('data-preview-image', '');
      figure.appendChild(img);
      const credit = fieldValue('image_author');
      if (credit) {
        figure.appendChild(makeElement('figcaption', 'muted', `Image: ${credit} · CC BY 4.0`));
      }
      fragment.appendChild(figure);
    }

    fragment.appendChild(renderLanguageBlock(
      'German',
      'de',
      titleDE || titleEN,
      organizer,
      location,
      descDE || descEN,
      link,
    ));
    fragment.appendChild(renderLanguageBlock(
      'English',
      'en',
      titleEN || titleDE,
      organizer,
      location,
      descEN || descDE,
      link,
    ));

    preview.replaceChildren(fragment);
  }

  // Values set from script fire no event, so the preview, the save check and
  // the campus map listen for this one on the form.
  function refresh() {
    form.dispatchEvent(new Event('input'));
  }

  const startDateEl = document.getElementById('start_date');
  const startTimeEl = document.getElementById('start_time');
  const endDateEl = document.getElementById('end_date');
  const endTimeEl = document.getElementById('end_time');
  const linkEl = document.getElementById('link');

  if (startDateEl && startTimeEl && endDateEl && endTimeEl) {
    let endTouched = Boolean(endTimeEl.value.trim() || endDateEl.value.trim());
    let autoDurationMinutes = 120;
    let previousStartDate = startDateEl.value.trim();

    function syncEndDateMin() {
      const startVal = startDateEl.value.trim();
      if (startVal) {
        endDateEl.min = startVal;
      } else {
        endDateEl.removeAttribute('min');
      }
    }

    function applyAutoEnd() {
      const startTime = startTimeEl.value.trim();
      if (!startTime) {
        endTimeEl.value = '';
        endDateEl.value = '';
        return;
      }
      if (!CANONICAL_TIME.test(startTime)) {
        return;
      }
      const result = computeEnd(startDateEl.value.trim(), startTime, autoDurationMinutes);
      endDateEl.value = result.endDate;
      endTimeEl.value = result.endTime;
    }

    function handleStartDateChange() {
      const newStartDate = startDateEl.value.trim();
      syncEndDateMin();
      if (!endTouched && CANONICAL_TIME.test(startTimeEl.value.trim())) {
        applyAutoEnd();
      } else if (endDateEl.value.trim() && previousStartDate && parseDate(newStartDate)) {
        const delta = diffDays(previousStartDate, endDateEl.value.trim());
        if (delta !== null && delta >= 0) {
          endDateEl.value = addDays(newStartDate, delta);
        }
      }
      previousStartDate = newStartDate;
    }

    function commitStartTime() {
      const normalized = normalizeClock(startTimeEl.value);
      if (startTimeEl.value !== normalized) {
        startTimeEl.value = normalized;
      }
      if (!endTouched) {
        applyAutoEnd();
      }
      refresh();
    }

    function commitEndTime() {
      const normalized = normalizeClock(endTimeEl.value);
      if (endTimeEl.value !== normalized) {
        endTimeEl.value = normalized;
      }
      refresh();
    }

    syncEndDateMin();

    startDateEl.addEventListener('change', handleStartDateChange);
    startTimeEl.addEventListener('input', () => {
      if (endTouched) {
        return;
      }
      const value = startTimeEl.value.trim();
      if (!value || CANONICAL_TIME.test(value)) {
        applyAutoEnd();
      }
    });
    startTimeEl.addEventListener('blur', commitStartTime);
    startTimeEl.addEventListener('change', commitStartTime);
    startTimeEl.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        commitStartTime();
      }
    });

    endTimeEl.addEventListener('input', () => {
      endTouched = true;
    });
    endTimeEl.addEventListener('blur', commitEndTime);
    endTimeEl.addEventListener('change', commitEndTime);
    endTimeEl.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        endTouched = true;
        commitEndTime();
      }
    });

    endDateEl.addEventListener('input', () => {
      endTouched = true;
    });
    endDateEl.addEventListener('change', () => {
      endTouched = true;
    });

    const shortcutsBar = document.querySelector('[data-schedule-shortcuts]');
    if (shortcutsBar) {
      shortcutsBar.hidden = false;
      for (const btn of shortcutsBar.querySelectorAll('[data-date-preset]')) {
        btn.addEventListener('click', () => {
          const preset = btn.dataset.datePreset;
          if (preset === 'today') {
            startDateEl.value = todayBerlin();
          } else if (preset === 'tomorrow') {
            startDateEl.value = addDays(todayBerlin(), 1);
          } else if (preset === 'next-week') {
            const base = parseDate(startDateEl.value.trim()) ? startDateEl.value.trim() : todayBerlin();
            startDateEl.value = addDays(base, 7);
          }
          handleStartDateChange();
          refresh();
        });
      }
      for (const btn of shortcutsBar.querySelectorAll('[data-duration-hours]')) {
        btn.addEventListener('click', () => {
          const hours = Number(btn.dataset.durationHours);
          if (!Number.isFinite(hours) || hours <= 0) {
            return;
          }
          autoDurationMinutes = hours * 60;
          endTouched = false;
          const normalized = normalizeClock(startTimeEl.value);
          if (normalized !== startTimeEl.value) {
            startTimeEl.value = normalized;
          }
          if (CANONICAL_TIME.test(normalized)) {
            applyAutoEnd();
            refresh();
          } else {
            startTimeEl.focus();
          }
        });
      }
      const allDayBtn = shortcutsBar.querySelector('[data-all-day]');
      if (allDayBtn) {
        allDayBtn.addEventListener('click', () => {
          if (!parseDate(startDateEl.value.trim())) {
            startDateEl.value = todayBerlin();
          }
          startTimeEl.value = '';
          endDateEl.value = '';
          endTimeEl.value = '';
          endTouched = false;
          autoDurationMinutes = 120;
          handleStartDateChange();
          refresh();
        });
      }
    }
  }

  if (linkEl) {
    function commitLink() {
      const normalized = normalizeLink(linkEl.value);
      if (linkEl.value !== normalized) {
        linkEl.value = normalized;
      }
      refresh();
    }
    linkEl.addEventListener('blur', commitLink);
    linkEl.addEventListener('change', commitLink);
    linkEl.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        commitLink();
      }
    });
  }

  form.addEventListener('input', renderPreview);
  form.addEventListener('change', renderPreview);
  renderPreview();

  // Disable the actions while the server would reject the form, and say why.
  // Mirrors eventInput.event; the pin and image scripts use setCustomValidity.
  const blockers = form.querySelector('[data-blockers]');
  const actions = Array.from(form.querySelectorAll('button[name="action"]'));

  function blockingReasons() {
    const reasons = [];
    if (!fieldValue('title') && !fieldValue('title_en')) {
      reasons.push('Enter an event title in German or English.');
    }
    // The link gains https:// when the field is left, so check it as it will be sent.
    const link = normalizeLink(fieldValue('link'));
    if (link && !safeHTTPS(link)) {
      reasons.push('Enter the link as an HTTPS address, for example https://example.org.');
    }
    const startDate = fieldValue('start_date');
    const startTime = normalizeClock(fieldValue('start_time'));
    const endDate = fieldValue('end_date');
    const endTime = normalizeClock(fieldValue('end_time'));
    if (!parseDate(startDate)) {
      reasons.push('Choose a start date.');
    }
    if ((startTime && !CANONICAL_TIME.test(startTime)) || (endTime && !CANONICAL_TIME.test(endTime))) {
      reasons.push('Enter times in 24-hour format, for example 18:30.');
    } else if ((endDate || endTime) && (!startTime || !endTime)) {
      reasons.push('Include both a start time and an end time, or leave the end blank.');
    } else if (endTime && parseDate(startDate) && `${endDate || startDate}T${endTime}` <= `${startDate}T${startTime}`) {
      reasons.push('Choose an end after the start.');
    }
    if (form.elements.navigatum.checked && !fieldValue('pin')) {
      reasons.push('Place the map pin, or untick “Publish to NavigaTUM”.');
    }
    for (const el of form.elements) {
      if (el.willValidate && el.validity.customError && !el.closest('[hidden]')) {
        reasons.push(el.validationMessage);
      }
    }
    if (form.dataset.uploading) {
      reasons.push('Wait for the image upload to finish.');
    }
    return reasons;
  }

  function updateBlockers() {
    const reasons = blockingReasons();
    blockers.querySelector('ul').replaceChildren(...reasons.map((reason) => makeElement('li', '', reason)));
    blockers.hidden = reasons.length === 0;
    for (const button of actions) {
      button.disabled = reasons.length > 0;
    }
  }

  if (blockers) {
    form.addEventListener('input', updateBlockers);
    form.addEventListener('change', updateBlockers);
    updateBlockers();
  }

  // Warn, like NavigaTUM, when an event with the same name already exists.
  // It never blocks: recurring events may share a name.
  const duplicateNote = form.querySelector('[data-duplicate]');
  let duplicateQuery = '';
  let duplicateTimer = 0;

  async function fetchDuplicate(titles, query) {
    const url = new URL(form.dataset.duplicates, window.location.href);
    for (const title of titles) {
      url.searchParams.append('title', title);
    }
    try {
      const response = await fetch(url, { headers: { Accept: 'application/json' }, credentials: 'same-origin' });
      const { duplicate } = response.ok ? await response.json() : {};
      if (query !== duplicateQuery) {
        return;
      }
      duplicateNote.hidden = !duplicate;
      if (duplicate) {
        duplicateNote.replaceChildren(`An event named “${duplicate.title}” already exists: ${duplicate.when}.`);
        let separator = ' ';
        for (const [href, label] of [[duplicate.url, 'Edit it instead'], [duplicate.copy_url, 'Start from a copy']]) {
          if (href) {
            const link = makeElement('a', '', label);
            link.href = href;
            duplicateNote.append(separator, link);
            separator = ' · ';
          }
        }
      }
    } catch {
      // The warning is a hint; a failed check changes nothing.
    }
  }

  function checkDuplicate() {
    const titles = [fieldValue('title'), fieldValue('title_en')].filter((title) => title.length >= 2);
    const query = titles.join('\n');
    if (query === duplicateQuery) {
      return;
    }
    duplicateQuery = query;
    window.clearTimeout(duplicateTimer);
    if (!titles.length) {
      duplicateNote.hidden = true;
      return;
    }
    duplicateTimer = window.setTimeout(() => fetchDuplicate(titles, query), 250);
  }

  if (duplicateNote && form.dataset.duplicates) {
    for (const id of ['title', 'title_en']) {
      document.getElementById(id)?.addEventListener('input', checkDuplicate);
    }
    checkDuplicate();
  }

  // Browser-native translation (Chrome / Edge Translator API).
  const translateBar = document.querySelector('[data-translate-bar]');
  const statusEl = document.querySelector('[data-translate-status]');
  if (
    !translateBar ||
    !('Translator' in self) ||
    typeof self.Translator.availability !== 'function' ||
    typeof self.Translator.create !== 'function'
  ) {
    return;
  }

  const buttons = Array.from(translateBar.querySelectorAll('[data-translate-from][data-translate-to]'));
  const langNames = { de: 'German', en: 'English' };
  const fieldIds = {
    de: { title: 'title', description: 'description' },
    en: { title: 'title_en', description: 'description_en' },
  };

  function setStatus(text) {
    if (statusEl) {
      statusEl.textContent = text;
    }
  }

  Promise.all(
    buttons.map(async (btn) => {
      const sourceLanguage = btn.dataset.translateFrom;
      const targetLanguage = btn.dataset.translateTo;
      try {
        const availability = await self.Translator.availability({ sourceLanguage, targetLanguage });
        if (availability && availability !== 'unavailable') {
          btn.hidden = false;
          return true;
        }
      } catch {
        // Leave button hidden if the pair is unsupported or blocked.
      }
      return false;
    }),
  ).then((results) => {
    if (results.some(Boolean)) {
      translateBar.hidden = false;
    }
  });

  for (const btn of buttons) {
    btn.addEventListener('click', async () => {
      const from = btn.dataset.translateFrom;
      const to = btn.dataset.translateTo;
      const srcTitle = document.getElementById(fieldIds[from].title);
      const srcDesc = document.getElementById(fieldIds[from].description);
      const dstTitle = document.getElementById(fieldIds[to].title);
      const dstDesc = document.getElementById(fieldIds[to].description);
      if (!srcTitle || !srcDesc || !dstTitle || !dstDesc) {
        return;
      }
      const titleText = srcTitle.value.trim();
      const descText = srcDesc.value.trim();
      if (!titleText && !descText) {
        setStatus(`Enter a ${langNames[from]} title or description first.`);
        return;
      }

      for (const b of buttons) {
        b.disabled = true;
      }
      setStatus('Translating…');
      let translator;
      try {
        translator = await self.Translator.create({
          sourceLanguage: from,
          targetLanguage: to,
          monitor(m) {
            m.addEventListener('downloadprogress', (e) => {
              if (e && typeof e.loaded === 'number') {
                setStatus(`Downloading language pack… ${Math.round(e.loaded * 100)}%`);
              }
            });
          },
        });
        if (titleText) {
          dstTitle.value = (await translator.translate(titleText)).trim();
        }
        if (descText) {
          dstDesc.value = (await translator.translate(descText)).trim();
        }
        dstTitle.dispatchEvent(new Event('input', { bubbles: true }));
        setStatus(`Translated ${langNames[from]} → ${langNames[to]}.`);
      } catch {
        setStatus('Translation failed in this browser.');
      } finally {
        if (translator && typeof translator.destroy === 'function') {
          translator.destroy();
        }
        for (const b of buttons) {
          b.disabled = false;
        }
      }
    });
  }
})();
