// 本地零外部依赖力导向知识图谱渲染器（替代公网 d3.js CDN；脚本随应用提供，无需外网）。
// 计算有界：节点与连线数量设上限，迭代自然衰减后停止；页面不可见时暂停。
// 交互可用：指针拖拽 + Tab/Enter/空格键盘激活；文档来源按段落定位，音频来源按时间戳定位。
(function () {
  'use strict';
  const svg = document.getElementById('graph-svg');
  if (!svg) return;
  const feedback = document.getElementById('graph-feedback');
  const NS = 'http://www.w3.org/2000/svg';
  const MAX_NODES = 140;
  const MAX_LINKS = 600;
  const el = (tag, attrs) => {
    const node = document.createElementNS(NS, tag);
    if (attrs) Object.entries(attrs).forEach(([k, v]) => node.setAttribute(k, String(v)));
    return node;
  };
  const palette = ['#4f46e5', '#0891b2', '#059669', '#d97706', '#dc2626', '#7c3aed', '#db2777', '#2563eb', '#65a30d', '#ea580c'];
  const fmtT = s => { const t = Math.floor(s || 0), m = Math.floor(t / 60), x = t % 60; return m + ':' + (x < 10 ? '0' : '') + x; };
  const isDocument = n => String(n && n.source_type) === 'document';
  const positionLabel = n => isDocument(n) ? '段落 ' + Math.max(1, Math.round(n.time_start || 0)) : fmtT(n.time_start);
  // 回链：文档没有原音，定位到对应段落锚点；音频来源定位到时间戳。
  function nodeHref(n) {
    const id = String(n.source_id || '');
    if (isDocument(n)) {
      return '/documents/' + encodeURIComponent(id) + '#' + id + '-p' + String(Math.max(1, Math.round(n.time_start || 0))).padStart(4, '0');
    }
    return '/sources/' + encodeURIComponent(String(n.source_type || '')) + '/' + encodeURIComponent(id) + '?t=' + Number(n.time_start || 0).toFixed(1);
  }
  function say(text) { if (feedback) feedback.textContent = text; }

  fetch('/api/graph', { credentials: 'same-origin' })
    .then(r => { if (!r.ok) throw new Error('HTTP ' + r.status); return r.json(); })
    .then(data => {
      const width = svg.clientWidth || 800;
      const height = svg.clientHeight || 520;
      svg.setAttribute('viewBox', `0 0 ${width} ${height}`);
      const allNodes = Array.isArray(data.nodes) ? data.nodes : [];
      if (allNodes.length === 0) {
        const empty = el('text', { x: width / 2, y: height / 2, 'text-anchor': 'middle', fill: '#94a3b8' });
        empty.textContent = '暂无关键要点。处理播客后自动生成。';
        svg.appendChild(empty);
        say('图谱为空：先处理来源并生成要点。');
        return;
      }

      const colColors = {};
      (data.collections || []).forEach((c, i) => { colColors[c.ID] = palette[i % palette.length]; });

      // 有界：节点按返回顺序截断，连线按节点集合过滤后再截断。
      const shown = allNodes.slice(0, MAX_NODES);
      const byId = new Map();
      const nodes = shown.map((d, idx) => {
        const angle = (2 * Math.PI * idx) / Math.max(1, shown.length);
        const radius = Math.min(width, height) * 0.28;
        const n = { ...d, x: width / 2 + Math.cos(angle) * radius, y: height / 2 + Math.sin(angle) * radius, vx: 0, vy: 0, fx: null, fy: null, degree: 0 };
        byId.set(n.id, n);
        return n;
      });

      const links = (data.links || []).map(l => {
        const s = byId.get(l.source), t = byId.get(l.target);
        if (!s || !t) return null;
        s.degree++; t.degree++;
        return { ...l, sourceNode: s, targetNode: t };
      }).filter(Boolean).slice(0, MAX_LINKS);

      const linkGroup = el('g');
      const nodeGroup = el('g');
      svg.append(linkGroup, nodeGroup);

      const linkEls = links.map(l => {
        const line = el('line', {
          stroke: l.type === 'collection' ? '#4f46e5' : '#94a3b8',
          'stroke-opacity': l.type === 'collection' ? 0.55 : 0.3,
          'stroke-width': l.type === 'collection' ? 2 : 1,
        });
        if (l.type === 'similar') line.setAttribute('stroke-dasharray', '4,4');
        linkGroup.appendChild(line);
        return line;
      });

      const nodeEls = nodes.map(n => {
        const r = 8 + Math.min(n.degree, 10) * 1.5;
        const g = el('g', { class: 'graph-node', tabindex: '0', role: 'button' });
        g.setAttribute('aria-label', (n.content || '关键要点') + '，出处 ' + (n.source_title || n.source_id) + '，' + positionLabel(n));
        const circle = el('circle', { r, fill: n.collection ? (colColors[n.collection] || '#4f46e5') : '#cbd5e1', stroke: '#fff', 'stroke-width': 1.5 });
        const label = el('text', { x: 0, y: r + 12, 'text-anchor': 'middle', 'font-size': '11px', fill: '#334155' });
        label.textContent = (n.content || '').length > 20 ? (n.content || '').slice(0, 19) + '…' : (n.content || '');
        const title = el('title');
        title.textContent = `${n.content}\n出处：${n.source_title}（${positionLabel(n)}）`;
        g.append(circle, label, title);
        nodeGroup.appendChild(g);

        function open() {
          window.location.href = nodeHref(n);
        }
        let moved = false;
        g.addEventListener('pointerdown', e => {
          moved = false;
          n.fx = n.x; n.fy = n.y;
          g.setPointerCapture(e.pointerId);
          alpha = Math.max(alpha, 0.35);
          startLoop();
        });
        g.addEventListener('pointermove', e => {
          if (n.fx === null) return;
          moved = true;
          const rect = svg.getBoundingClientRect();
          n.fx = ((e.clientX - rect.left) / Math.max(1, rect.width)) * width;
          n.fy = ((e.clientY - rect.top) / Math.max(1, rect.height)) * height;
        });
        g.addEventListener('pointerup', () => {
          n.fx = null; n.fy = null;
          if (!moved) open();
        });
        g.addEventListener('pointercancel', () => { n.fx = null; n.fy = null; });
        g.addEventListener('keydown', e => {
          if (e.key === 'Enter' || e.key === ' ' || e.key === 'Spacebar') {
            e.preventDefault();
            open();
          } else if (e.key === 'Escape') {
            n.fx = null; n.fy = null;
            g.blur();
          }
        });
        g.addEventListener('focus', () => { alpha = Math.max(alpha, 0.2); startLoop(); });
        return g;
      });

      let alpha = 1.0, running = false, frame = 0;
      function step() {
        frame = 0;
        for (let i = 0; i < nodes.length; i++) {
          const a = nodes[i];
          a.vx += (width / 2 - a.x) * 0.008 * alpha;
          a.vy += (height / 2 - a.y) * 0.008 * alpha;
          for (let j = i + 1; j < nodes.length; j++) {
            const b = nodes[j];
            const dx = b.x - a.x, dy = b.y - a.y;
            const dist2 = dx * dx + dy * dy + 1;
            let force = (320 * alpha) / dist2;
            const dist = Math.sqrt(dist2);
            const minDist = 26 + (a.degree + b.degree) * 1.2;
            if (dist < minDist) force += (minDist - dist) * 0.12;
            const fx = (dx / dist) * force, fy = (dy / dist) * force;
            a.vx -= fx; a.vy -= fy;
            b.vx += fx; b.vy += fy;
          }
        }
        links.forEach(l => {
          const a = l.sourceNode, b = l.targetNode;
          const targetDist = l.type === 'collection' ? 65 : 145;
          const strength = (l.type === 'collection' ? 0.08 : 0.025) * alpha;
          const dx = b.x - a.x, dy = b.y - a.y;
          const dist = Math.sqrt(dx * dx + dy * dy) || 1;
          const delta = (dist - targetDist) * strength;
          const fx = (dx / dist) * delta, fy = (dy / dist) * delta;
          a.vx += fx; a.vy += fy;
          b.vx -= fx; b.vy -= fy;
        });
        nodes.forEach((n, idx) => {
          if (n.fx !== null) { n.x = n.fx; n.y = n.fy; n.vx = 0; n.vy = 0; }
          else {
            n.vx *= 0.78; n.vy *= 0.78;
            n.x = Math.max(30, Math.min(width - 30, n.x + n.vx));
            n.y = Math.max(30, Math.min(height - 30, n.y + n.vy));
          }
          nodeEls[idx].setAttribute('transform', `translate(${n.x.toFixed(1)},${n.y.toFixed(1)})`);
        });
        links.forEach((l, idx) => {
          linkEls[idx].setAttribute('x1', l.sourceNode.x.toFixed(1));
          linkEls[idx].setAttribute('y1', l.sourceNode.y.toFixed(1));
          linkEls[idx].setAttribute('x2', l.targetNode.x.toFixed(1));
          linkEls[idx].setAttribute('y2', l.targetNode.y.toFixed(1));
        });
        alpha *= 0.965;
        if (alpha > 0.015 && !document.hidden) frame = requestAnimationFrame(step);
        else running = false;
      }
      function startLoop() {
        if (running || document.hidden) return;
        running = true;
        frame = requestAnimationFrame(step);
      }
      // 页面隐藏时停帧，回到前台再继续；避免后台常驻计算。
      document.addEventListener('visibilitychange', () => {
        if (document.hidden) { cancelAnimationFrame(frame); running = false; }
        else startLoop();
      });
      startLoop();
      const hiddenCount = allNodes.length - nodes.length;
      say(`显示 ${nodes.length} 个要点${hiddenCount > 0 ? '（共 ' + allNodes.length + ' 个，超出上限 ' + MAX_NODES + ' 个未显示）' : ''}。Tab 选中节点后按 Enter 打开出处。`);
    })
    .catch(error => say('图谱加载失败：' + error.message + '。可刷新重试；图谱数据不会离线缓存。'));
})();
