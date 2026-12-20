# Admin dashboard UI

Server-rendered HTML: `templates/*.html` plus the single stylesheet `style.css`. New UI reuses the existing components (`.button-*`, `.badge`, `.panel`, `.filter-bar`, `.notice`, `.empty-state`) before it adds a class.

## Colors

- Every color is a custom property in `:root` at the top of `style.css`, with its dark value in the `@media (prefers-color-scheme: dark)` block. A new color needs both values. Use `var(--…)` in rules instead of hex literals.
- Roles: `--page` behind everything, `--surface` and `--surface-soft` for panels and fills, `--text` and `--muted` for type, `--primary` for links, focus rings and the primary button.
- Change states come in text/background pairs: `--added`/`--added-soft`, `--removed`/`--removed-soft`, `--warning`/`--warning-soft`. Use the strong value for text or borders on top of its `-soft` background.
- System status uses `--good`, `--warn`, `--crit` and `--info`. Text carries the state, and color is only a 3px accent, so the page still reads in grayscale and for color-blind operators.
- Contrast is WCAG AA: 4.5:1 for text, 3:1 for borders that mark a control. That is why form fields use `--field-border` (`#767676`, the lightest gray that passes on white) and `--border` (`#d5d5d5`) only separates decorative surfaces.

## Shape

- Corners are square: every `border-radius` in `style.css` is `0`, set explicitly on inputs, buttons, badges, cards and images to override browser defaults. New components do the same.
- Surfaces are flat: a 1px `var(--border)` outline instead of shadows. A dashed border marks an empty state.
- Type is the system font stack at a 14px base, with the `ui-monospace` stack for codes and IDs.
- Layouts collapse at the 900px, 760px and 600px breakpoints. Check a new layout at 600px.
