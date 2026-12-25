// Sample every glyph from elapsed time so a dropped frame never extends the molt.
(() => {
  const scene = document.querySelector('.ascii-scene');
  const reduced = matchMedia('(prefers-reduced-motion: reduce)');
  if (!scene || reduced.matches) return;
  const adult = scene.querySelector('.ascii-adult');
  const shell = scene.querySelector('.ascii-shell');
  const dust = scene.querySelector('.ascii-dust');
  const silhouette = adult.textContent;
  const lines = silhouette.split('\n');
  const outer = shell.textContent.split('\n');
  const cols = Math.max(...outer.map(line => line.length));
  const cells = [];
  for (const [row, line] of outer.entries()) {
    for (let col = 0; col < cols; col++) {
      const glyph = lines[row]?.[col] || ' ';
      const flake = line[col] || ' ';
      if (glyph === ' ' && flake === ' ') continue;
      const side = col / cols - 0.5;
      const start = 80 + 720 * row / outer.length + 360 * Math.abs(side) + 160 * Math.random();
      cells.push({ row, col, glyph, flake, start, drift: 10 * side + Math.random() - 0.5 });
    }
  }
  const grid = rows => Array.from({ length: rows }, () => Array(cols).fill(' '));
  const draw = (node, grid) => { node.textContent = grid.map(row => row.join('')).join('\n'); };
  const begin = performance.now();
  function frame(now) {
    const elapsed = now - begin;
    if (elapsed >= 1800 || reduced.matches) {
      adult.textContent = silhouette;
      shell.textContent = dust.textContent = '';
      scene.classList.remove('is-playing');
      return;
    }
    const art = grid(lines.length);
    const layer = grid(outer.length);
    const flakes = grid(outer.length + 4);
    for (const { row, col, glyph, flake, start, drift } of cells) {
      const age = (elapsed - start) / 660;
      if (age < 0) { layer[row][col] = flake; continue; }
      art[row][col] = glyph;
      if (age >= 1 || flake === ' ') continue;
      const y = row + Math.round(10 * age * age);
      const x = col + Math.round(drift * age);
      if (y < flakes.length && x >= 0 && x < cols) flakes[y][x] = '*+=-:.'[Math.floor(age * 6)];
    }
    draw(adult, art);
    draw(shell, layer);
    draw(dust, flakes);
    scene.classList.add('is-playing');
    requestAnimationFrame(frame);
  }
  requestAnimationFrame(frame);
})();
