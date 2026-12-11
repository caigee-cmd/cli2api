import{a as e,c as t,n}from"./shim-mfK0Rmj6.js";import{n as r,t as i}from"./TimeRangePicker-B4zQUaq7.js";import{a}from"./format-aDcLJZRg.js";import{v as o,x as s}from"./index-DZVePu6v.js";import{t as c}from"./FilterToggle-XcTVrcVX.js";var l=t(e(),1),u=n();function d(e){let t=Array.from(e),n=[],r=0,i=0;for(let e=t.length-1;e>=0;e--){let a=t[e];a>=`0`&&a<=`9`?n.unshift({key:`d${r++}`,digit:a.charCodeAt(0)-48}):n.unshift({key:`s${i++}`,char:a})}return n}var f=e=>(e%10+10)%10,p=e=>1-(1-e)**4,m=(e,t)=>{e.style.transform=`translateY(${-f(t)/11*100}%)`};function h({value:e,kind:t=`int`,duration:n=900,className:r}){let i=(0,l.useMemo)(()=>a(e,t),[e,t]),o=(0,l.useMemo)(()=>d(i),[i]),s=(0,l.useRef)(null),c=(0,l.useRef)(new Map),h=(0,l.useRef)(new Map),_=(0,l.useRef)(0),v=(0,l.useRef)(!0),y=(0,l.useRef)(!1),b=(0,l.useRef)(new Set),x=(0,l.useRef)(new Set),S=new Set(o.filter(e=>`digit`in e).map(e=>e.key));for(let e of S)y.current&&!x.current.has(e)&&b.current.add(e);for(let e of b.current)S.has(e)||b.current.delete(e);return x.current=S,(0,l.useEffect)(()=>{y.current=!0},[]),(0,l.useEffect)(()=>{e!==_.current&&(v.current=e>_.current),_.current=e;let t=window.matchMedia(`(prefers-reduced-motion: reduce)`).matches,r=new Set;for(let e of o){if(!(`digit`in e))continue;r.add(e.key);let n=c.current.get(e.key)??{pos:0,from:0,to:0},i=v.current?f(e.digit-n.pos):-f(n.pos-e.digit);n.from=n.pos,n.to=n.pos+i,t&&(n.pos=n.from=n.to),c.current.set(e.key,n)}for(let e of c.current.keys())r.has(e)||c.current.delete(e);let i=()=>{for(let[e,t]of c.current){let n=h.current.get(e);n&&m(n,t.pos)}};if(t)return i();let a=0,s=performance.now(),l=e=>{let t=Math.min(1,(e-s)/n),r=p(t);for(let e of c.current.values())e.pos=e.from+(e.to-e.from)*r;i(),t<1&&(a=requestAnimationFrame(l))};return a=requestAnimationFrame(l),()=>cancelAnimationFrame(a)},[o,e,n]),(0,u.jsxs)(u.Fragment,{children:[(0,u.jsx)(`style`,{href:`ui-number-ticker`,precedence:`default`,children:g}),(0,u.jsxs)(`span`,{ref:s,className:[`ui-nt`,r].filter(Boolean).join(` `),"aria-live":`polite`,children:[(0,u.jsx)(`span`,{className:`ui-nt__sr`,children:i}),(0,u.jsx)(`span`,{className:`ui-nt__track`,"aria-hidden":`true`,children:o.map(e=>`digit`in e?(0,u.jsx)(`span`,{className:`ui-nt__col`,"data-enter":b.current.has(e.key)||void 0,children:(0,u.jsx)(`span`,{className:`ui-nt__stack`,ref:t=>{if(t)return h.current.set(e.key,t),m(t,c.current.get(e.key)?.pos??0),()=>{h.current.get(e.key)===t&&h.current.delete(e.key)}},children:[0,1,2,3,4,5,6,7,8,9,0].map((e,t)=>(0,u.jsx)(`span`,{className:`ui-nt__cell`,children:e},t))})},e.key):(0,u.jsx)(`span`,{className:`ui-nt__static`,children:e.char},e.key))})]})]})}var g=`
.ui-nt {
  --ui-nt-lh: 1.15em;
  --ui-nt-ease: cubic-bezier(0.22, 1, 0.36, 1);
  position: relative;
  display: inline-flex;
  line-height: var(--ui-nt-lh);
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}
.ui-nt__sr {
  position: absolute;
  width: 1px;
  height: 1px;
  margin: -1px;
  padding: 0;
  overflow: hidden;
  clip: rect(0 0 0 0);
  white-space: nowrap;
  border: 0;
}
.ui-nt__track {
  display: inline-flex;
  align-items: flex-start;
  height: var(--ui-nt-lh);
  line-height: var(--ui-nt-lh);
}
.ui-nt__col {
  display: inline-block;
  height: var(--ui-nt-lh);
  overflow: hidden;
  /* Soft top and bottom edges while digits pass through */
  -webkit-mask-image: linear-gradient(transparent, #000 14%, #000 86%, transparent);
  mask-image: linear-gradient(transparent, #000 14%, #000 86%, transparent);
}
.ui-nt__col[data-enter] { animation: ui-nt-in 450ms var(--ui-nt-ease) both; }
.ui-nt__stack {
  display: flex;
  flex-direction: column;
  will-change: transform;
}
.ui-nt__cell,
.ui-nt__static {
  display: block;
  height: var(--ui-nt-lh);
  text-align: center;
}
.ui-nt__static { white-space: pre; }

@keyframes ui-nt-in {
  from { transform: translateY(-35%); }
}
@media (prefers-reduced-motion: reduce) {
  .ui-nt__col[data-enter] { animation: none; }
}

/* Dark mode: follows a .dark class or data-theme="dark" on any ancestor, e.g. <html>.
   The ticker inherits its color, so nothing needs to change here. */
:where(.dark, [data-theme="dark"]) .ui-nt {
  --ui-nt-lh: 1.15em;
}
`,_=o.slow*1e3,v=`cubic-bezier(0.22, 1, 0.36, 1)`;function y(e){e?.getAnimations().forEach(e=>e.cancel())}function b({id:e,children:t,className:n,busy:r=!1}){let i=(0,l.useRef)(null),a=(0,l.useRef)(null),o=(0,l.useRef)(null),c=(0,l.useRef)(e),d=(0,l.useRef)(null),f=(0,l.useRef)(0),[p,m]=(0,l.useState)(null);return(0,l.useLayoutEffect)(()=>{let t=i.current,n=a.current;if(!t||!n)return;let r=n.offsetHeight;if(c.current!==e){let i=d.current;if(c.current=e,i&&!s()&&!document.hidden&&i){m(i.innerHTML),y(n);let e=n.animate([{opacity:0,filter:`blur(8px)`,transform:`scale(0.985)`},{opacity:1,filter:`blur(0px)`,transform:`none`}],{duration:_,easing:v,fill:`both`});e.onfinish=()=>e.cancel();let a=t.hasAttribute(`data-busy`)?t.getBoundingClientRect().height:f.current;a>0&&Math.abs(a-r)>=1&&(t.style.transition=`none`,t.style.height=`${a}px`,t.offsetHeight,t.style.transition=`height ${_}ms ${v}`,t.style.height=`${r}px`)}else t&&(y(n),t.style.height=``,t.style.transition=``,m(null))}f.current=r,d.current=n.cloneNode(!0)},[e,t]),(0,l.useLayoutEffect)(()=>{let e=o.current;!e||!p||s()||(e.getAnimations().forEach(e=>e.cancel()),e.animate([{opacity:1,filter:`blur(0px)`,transform:`none`},{opacity:0,filter:`blur(8px)`,transform:`scale(1.015)`}],{duration:_*.8,easing:`ease-in`,fill:`both`}))},[p]),(0,l.useEffect)(()=>{if(!p)return;let e=i.current,t=window.setTimeout(()=>{y(a.current),y(o.current),e&&(e.style.height=``,e.style.transition=``),m(null)},_+40);return()=>window.clearTimeout(t)},[p]),(0,u.jsxs)(`div`,{ref:i,className:[`blur-x`,n].filter(Boolean).join(` `),"data-busy":p?``:void 0,"aria-busy":r||void 0,children:[(0,u.jsx)(`div`,{ref:a,className:`blur-x__layer`,children:t}),p?(0,u.jsx)(`div`,{ref:o,className:`blur-x__layer blur-x__layer--out`,"aria-hidden":`true`,inert:!0,dangerouslySetInnerHTML:{__html:p}}):null]})}var x={today:`statsWindowToday`,1:`statsWindow1h`,24:`statsWindow24h`,168:`statsWindow7d`,720:`statsWindow30d`,custom:`statsWindowCustom`};function S(e,t){if(e===`today`){let e=new Date;return e.setHours(0,0,0,0),{from:e.toISOString()}}if(e===`custom`){let e=r(t?.start),n=r(t?.end,!0);return e&&n?{from:e,to:n}:null}if(e===`720`){let e=new Date;return{from:new Date(e.getTime()-2592e6).toISOString(),to:e.toISOString()}}return{hours:Number(e)}}function C({value:e,onChange:t,custom:n,onCustomChange:r,onBusy:a,t:o}){return(0,u.jsxs)(u.Fragment,{children:[(0,u.jsx)(c,{value:e,onChange:r=>{let i=r;e!==i&&((i!==`custom`||n)&&a?.(),t(i))},ariaLabel:o(`statsTraffic`),options:Object.keys(x).map(e=>({id:e,label:o(x[e])}))}),e===`custom`?(0,u.jsx)(i,{className:`w-[min(100%,24rem)]`,value:n,onChange:e=>{e&&a?.(),r(e)},ariaLabel:o(`statsWindowCustom`),fromLabel:o(`logsTimeFrom`),toLabel:o(`logsTimeTo`)}):null]})}function w(e,t,n){let r=new URLSearchParams;for(let[t,n]of Object.entries(e))n&&r.set(t,n);let i=Date.parse(t),a=Date.parse(n);return Number.isFinite(i)&&Number.isFinite(a)&&(r.set(`from`,new Date(Math.floor(i/6e4)*6e4).toISOString()),r.set(`to`,new Date(Math.ceil(a/6e4)*6e4-6e4).toISOString())),`/logs?${r}`}export{b as a,S as i,C as n,h as o,x as r,w as t};