// Applies the saved or system theme before first paint to avoid a flash.
(() => {
  let theme = null;
  try { theme = localStorage.getItem('cicadel-theme'); } catch {}
  if (!theme) theme = matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
  document.documentElement.classList.toggle('light', theme === 'light');
  document.documentElement.classList.add('js');
})();
