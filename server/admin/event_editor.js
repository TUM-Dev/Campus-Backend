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

  const existingImage = preview.querySelector('img[data-preview-image]');
  const imageSrc = existingImage ? existingImage.getAttribute('src') : '';

  const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
  const DAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];

  function fieldValue(id) {
    const el = document.getElementById(id);
    return el ? el.value.trim() : '';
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
      when += ` · ${startTime}`;
    }
    if (endDateStr || endTime) {
      if (!startTime || !endTime) {
        return `${when} (include both start and end times)`;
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
    if (imageSrc) {
      const img = document.createElement('img');
      img.src = imageSrc;
      img.alt = '';
      img.setAttribute('data-preview-image', '');
      fragment.appendChild(img);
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

  form.addEventListener('input', renderPreview);
  form.addEventListener('change', renderPreview);
  renderPreview();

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
        renderPreview();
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
