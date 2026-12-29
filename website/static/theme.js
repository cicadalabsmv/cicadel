// Applies the saved theme before first paint, defaulting to the calm light theme.
(() => {
  let theme = null;
  try { theme = localStorage.getItem('cicadel-theme'); } catch {}
  if (!theme) theme = 'light';
  document.documentElement.classList.toggle('light', theme === 'light');
  document.documentElement.classList.add('js');
})();
