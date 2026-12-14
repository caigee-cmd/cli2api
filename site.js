const $ = (q, root = document) => root.querySelector(q);
const status = $('output');
let toastTimer;
function toast(message) {
  status.textContent = message;
  status.classList.add('show');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => status.classList.remove('show'), 1800);
}

const curve = $('#curve')?.getAttribute('d');
if (curve) $('#area').setAttribute('d', `${curve} L300 70 L0 70 Z`);

$('#theme').addEventListener('click', () => {
  const dark = document.documentElement.classList.toggle('dark');
  localStorage.theme = dark ? 'dark' : 'light';
});

const menuButton = $('#menu');
menuButton.addEventListener('click', () => {
  const open = $('nav').classList.toggle('open');
  menuButton.setAttribute('aria-expanded', String(open));
});
$('nav').addEventListener('click', event => {
  if (event.target.closest('a')) {
    $('nav').classList.remove('open');
    menuButton.setAttribute('aria-expanded', 'false');
  }
});

const commands = {
  unix: 'git clone https://github.com/caigee-cmd/cli2api.git\ncd cli2api\n./scripts/start.sh',
  windows: 'git clone https://github.com/caigee-cmd/cli2api.git\ncd cli2api\n.\\scripts\\start.ps1'
};
let activePlatform = 'unix';
document.querySelectorAll('.tabs button[aria-pressed]').forEach((button, index) => {
  button.addEventListener('click', () => {
    activePlatform = index === 0 ? 'unix' : 'windows';
    document.querySelectorAll('.tabs button[aria-pressed]').forEach((tab, i) => tab.setAttribute('aria-pressed', String(i === index)));
    $('#cmd').textContent = commands[activePlatform];
  });
});

document.querySelectorAll('[data-copy]').forEach(button => {
  button.addEventListener('click', async () => {
    const text = button.dataset.copy === 'cmd' ? commands[activePlatform] : $('#' + button.dataset.copy).textContent;
    try {
      await navigator.clipboard.writeText(text);
      toast('已复制到剪贴板');
    } catch {
      const field = document.createElement('textarea');
      field.value = text;
      field.style.position = 'fixed';
      field.style.opacity = '0';
      document.body.append(field);
      field.select();
      document.execCommand('copy');
      field.remove();
      toast('已复制到剪贴板');
    }
  });
});

const protocols = document.querySelectorAll('.protocols button');
protocols.forEach(button => button.addEventListener('click', () => {
  protocols.forEach(item => item.setAttribute('aria-pressed', String(item === button)));
  $('#path').textContent = button.dataset.path;
  $('.route').getAnimations({ subtree: true }).forEach(animation => animation.currentTime = 0);
}));

if ('IntersectionObserver' in window) {
  const tour = new IntersectionObserver(entries => {
    for (const entry of entries) {
      if (!entry.isIntersecting) continue;
      entry.target.classList.add('arrive');
      tour.unobserve(entry.target);
    }
  });
  document.querySelectorAll('.story, #platforms, #scenarios, .community').forEach(section => tour.observe(section));
}

const viewer = $('#viewer');
if (viewer?.showModal) {
  const pane = $('#viewer div');
  const zoom = $('#zoom');
  function setZoom(enlarged, x = 0, y = 0) {
    pane.classList.toggle('enlarged', enlarged);
    zoom.textContent = enlarged ? '缩小' : '放大';
    pane.scrollTo(x * pane.scrollWidth - pane.clientWidth / 2,
                  y * pane.scrollHeight - pane.clientHeight / 2);
  }

  document.querySelectorAll('#console a[aria-haspopup="dialog"]').forEach(link => {
    link.addEventListener('click', event => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      event.preventDefault();
      viewer.showModal();
      setZoom(viewer.clientWidth < 760);
    });
  });
  zoom.addEventListener('click', () => setZoom(!pane.classList.contains('enlarged'), .5, .5));
  $('#viewer img').addEventListener('click', event => {
    const image = event.currentTarget;
    setZoom(!pane.classList.contains('enlarged'), event.offsetX / image.width, event.offsetY / image.height);
  });
  viewer.addEventListener('click', event => {
    if (event.target === viewer) viewer.close();
  });
}
