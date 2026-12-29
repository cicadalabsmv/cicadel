// A short, seekable illustration. Render every device from the same clock so
// dragging the slider, changing roles and replaying always show the same frame.
(() => {
  const reel = document.querySelector('.reel');
  const screens = reel.querySelector('.screens');
  const roles = [...reel.querySelectorAll('.roles button')];
  const play = document.getElementById('review-play');
  const slider = document.getElementById('review-time');
  const elapsed = document.getElementById('review-elapsed');
  const chapter = document.getElementById('review-chapter');
  const duration = Number(slider.max);
  const examples = [
    {
      title: 'Publish a trail', action: 'Publish trail', done: '✓ Published',
      description: 'An editor publishes Alpine Loop', options: ['Easy', 'Moderate', 'Hard'],
    },
    {
      title: 'Save a trail', action: 'Save trail', done: '✓ Saved',
      description: 'A hiker saves Alpine Loop', options: ['Favorites', 'Weekend', 'Summer'],
    },
  ];
  let example = examples[0];
  let timer;

  function render(seconds) {
    const scene = seconds === 0 ? 'start' : seconds < 4 ? 'type' :
      seconds < 7 ? 'select' : seconds < 10 ? 'hover' : 'done';
    const title = 'Alpine Loop';
    const name = scene === 'type' ? title.slice(0, Math.floor(seconds * 4)) : title;
    screens.dataset.scene = scene;
    slider.value = seconds;
    slider.style.setProperty('--progress', (seconds / duration) * 100 + '%');
    elapsed.textContent = '0:' + String(Math.floor(seconds)).padStart(2, '0');
    slider.setAttribute('aria-valuetext', elapsed.textContent + ' of 0:12');
    for (const field of screens.querySelectorAll('.trail-name')) field.textContent = name;
    for (const field of screens.querySelectorAll('.trail-submit')) {
      field.textContent = scene === 'done' ? example.done : example.action;
    }
  }
  function pause() {
    clearInterval(timer);
    timer = undefined;
    reel.classList.remove('playing');
    play.setAttribute('aria-label', 'Play example review');
  }
  function start() {
    if (slider.valueAsNumber >= duration) render(0);
    const started = performance.now() - slider.valueAsNumber * 1000;
    reel.classList.add('playing');
    play.setAttribute('aria-label', 'Pause example review');
    timer = setInterval(() => {
      const seconds = (performance.now() - started) / 1000;
      render(Math.min(seconds, duration));
      if (seconds >= duration) pause();
    }, 100);
  }
  roles.forEach((button, index) => button.addEventListener('click', () => {
    if (example === examples[index]) return;
    pause();
    example = examples[index];
    roles.forEach(role => role.setAttribute('aria-pressed', String(role === button)));
    chapter.textContent = example.title;
    screens.setAttribute('aria-label', example.description + ' in a macOS browser, on an iPhone and on a Google Pixel.');
    for (const field of screens.querySelectorAll('.trail-choice')) field.textContent = example.options[1];
    for (const list of screens.querySelectorAll('.trail-options')) {
      example.options.forEach((option, i) => { list.children[i].textContent = option; });
    }
    render(0);
  }));
  play.addEventListener('click', () => timer ? pause() : start());
  slider.addEventListener('input', () => {
    pause();
    render(slider.valueAsNumber);
  });
  render(0);
  reel.classList.add('ready');
})();
