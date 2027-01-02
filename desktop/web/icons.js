// All strokes share a 24-unit grid. Paths and the folded hexagon are drawn for CodexRM.
const paths = {
  side: 'M5 4h14a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2Zm4 0v16',
  panel: 'M5 4h14a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2Zm10 0v16',
  plus: 'M5 12h14M12 5v14',
  minus: 'M5 12h14',
  max: 'M5 5h14v14H5z',
  restore: 'M8 8V5h11v11h-3M5 8h11v11H5z',
  x: 'm5 5 14 14M5 19 19 5',
  up: 'M12 20V4m-7 7 7-7 7 7',
  down: 'm6 9 6 6 6-6',
  next: 'm9 6 6 6-6 6',
  arrow: 'M5 19 18 6M7 6h11v11',
  back: 'M20 12H4m7-7-7 7 7 7',
  home: 'M3 4h7v7H3zM14 4h7v5h-7zM3 15h7v5H3zM14 13h7v7h-7z',
  diff: 'M8 4H5a2 2 0 0 0-2 2v12a2 2 0 0 0 2 2h3M16 4h3a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-3M7 12h4M14 12h4m-2-2v4M12.5 3v4m0 10v4',
  phone: 'M8 2h8a2 2 0 0 1 2 2v16a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2Zm3 17h2',
  transfer: 'M4 7h16l-4-4m4 14H4l4 4',
  settings: 'M10 3h4l.7 2.1 2.1 1.2 2.3-.3 2 3.5-1.5 1.7v2l1.5 1.7-2 3.5-2.3-.4-2.1 1.2L14 21h-4l-.7-1.8L7.2 18l-2.3.4-2-3.5 1.5-1.7v-2L2.9 9.5l2-3.5 2.3.3 2.1-1.2z M15.3 12a3.3 3.3 0 1 1-6.6 0 3.3 3.3 0 1 1 6.6 0Z',
  search: 'M17 10a7 7 0 1 1-14 0 7 7 0 1 1 14 0Zm-2 5 6 6',
  folder: 'M3 7a2 2 0 0 1 2-2h5l2 2h7a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2zM3 10h18',
  archive: 'M3 4h18v5H3zM5 9v11h14V9m-9 4h4',
  pin: 'm15 3 6 6-3.8 1.5-3.1 4 .6 3.5-8.8-8.8 3.5.6 4-3.1zM10 14l-7 7',
  more: 'M5 12h.2m6.7 0h.2m6.7 0h.2',
  edit: 'M4 15 16 3l5 5L9 20l-6 1zM13 6l5 5',
  trash: 'M3 6h18M6 6l1 15h10l1-15m-9 0V3h6v3m-5 4v7m4-7v7',
  sun: 'M16 12a4 4 0 1 1-8 0 4 4 0 1 1 8 0ZM12 2v2m0 16v2M2 12h2m16 0h2M5 5l1.5 1.5m11 11L19 19M5 19l1.5-1.5m11-11L19 5',
  moon: 'M20 15A9 9 0 0 1 9 4a9 9 0 1 0 11 11Z',
  terminal: 'm4 6 6 6-6 6m9 0h7',
  hub: 'M7 9a5 5 0 0 1 10 0m-14 0a9 9 0 0 1 18 0M12 15v5m-5 0h10m-3-8a2 2 0 1 1-4 0 2 2 0 1 1 4 0Z',
  code: 'm7 7-5 5 5 5m10-10 5 5-5 5M14 4l-4 16',
  bug: 'M6 10a6 6 0 0 1 12 0v5a6 6 0 0 1-12 0zM7 9h10M12 13v7M3 12h3m12 0h3M8 5 6 3m10 2 2-2M6 8 3 6m15 2 3-2M6 16l-3 2m15-2 3 2',
  sparkle: 'm10 4 2.2 6.8L19 13l-6.8 2.2L10 22l-2.2-6.8L1 13l6.8-2.2zM19 2v6m-3-3h6',
  book: 'M12 6Q8 3 2 5v14q6-2 10 1 4-3 10-1V5q-6-2-10 1v14',
  history: 'M4 10a8.5 8.5 0 1 1 1 7M4 5v5h5m3-3v5l4 2',
  clip: 'm8 12 7-7a4 4 0 0 1 6 6L11 21A6 6 0 0 1 3 12L13 2m4 6-9 9a2 2 0 0 1-3-3l7-7',
  cube: 'm12 2 9 5v10l-9 5-9-5V7zM3 7l9 5 9-5M12 12v10m-4-17 9 5',
  effort: 'M4 18A9 9 0 1 1 20 18ZM12 15l5-6M8 10l-1-1M12 7V6',
  shield: 'M12 2q4 3 9 3c0 10-3 14-9 17C6 19 3 15 3 5q5 0 9-3ZM8 12l3 3 5-6',
  stop: 'M6 6h12v12H6Z',
  file: 'M5 3h9l5 5v13H5zM14 3v6h5m-11 4h8m-8 4h5',
  pulse: 'M2 12h5l3-8 4 16 3-8h5',
  refresh: 'M4 10a8 8 0 0 1 14-4l2 3m0-5v5h-5m5 5a8 8 0 0 1-14 4l-2-3m0 5v-5h5',
  check: 'm5 12 4 4L19 6',
  info: 'M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0ZM12 11v5m0-9v.3',
  chat: 'M4 19V6q0-2 2-2h12q2 0 2 2v9q0 2-2 2H8l-4 3z',
}
export function icon(name, size = 17) {
  return `<svg aria-hidden="true" width="${size}" height="${size}" viewBox="0 0 24 24" fill="${name === 'stop' ? 'currentColor' : 'none'}" stroke="currentColor" stroke-width="${name === 'more' ? 3.5 : 1.7}" stroke-linecap="round" stroke-linejoin="round"><path d="${paths[name] || paths.info}"/></svg>`
}

export function emblem(size = 32) {
  return `<svg class="emblem" aria-hidden="true" width="${size}" height="${size}" viewBox="0 0 64 64" fill="none">
    <path fill="#4f8cff" d="M32 2 58 17v11L32 13 16 22v20l16 9 10-6 10 6-20 11L6 47V17z"/>
    <path fill="#22d3ee" d="M6 17 32 2l9.5 5.5L16 22v11L6 39z"/>
    <path fill="#6671f5" d="m24 27 9-5 25 14v11l-10-6-8 5-9-5 8-5z"/>
    <path fill="#329cf3" d="m24 27 9-5 15 8.5-9 5.5z"/>
  </svg>`
}
