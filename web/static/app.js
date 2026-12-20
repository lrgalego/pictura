// App-wide progressive enhancements, delegated so htmx morphs and swaps
// keep working without inline script blocks or inline event handlers.
(function () {
  function syncWordCount() {
    var box = document.getElementById('script');
    var out = document.getElementById('script-count');
    if (!box || !out) return;
    var n = (box.innerText || '').trim().split(/\s+/).filter(Boolean).length;
    out.textContent = n + (n === 1 ? ' word' : ' words') + ' so far. Around 30 is the minimum.';
  }

  document.addEventListener('submit', function (e) {
    var form = e.target;
    if (!form || !form.classList || !form.classList.contains('script-form')) return;
    var box = document.getElementById('script');
    if (box && form.elements.script_html) {
      form.elements.script_html.value = box.innerHTML;
    }
  });

  document.addEventListener('change', function (e) {
    var input = e.target;
    if (input && input.matches && input.matches('input[data-autosubmit]') && input.form) {
      input.form.requestSubmit();
    }
  });

  document.addEventListener('input', function (e) {
    if (e.target && e.target.id === 'script') {
      syncWordCount();
    }
  });

  document.addEventListener('DOMContentLoaded', syncWordCount);
  document.addEventListener('htmx:after:swap', syncWordCount);
})();
