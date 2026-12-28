import{r as e}from"./rolldown-runtime-BLXQ4ufn.js";import{st as t,ut as n}from"./index-zYoRUCQ5.js";import{m as r}from"./charts-tTi3o0wR.js";import{Ar as i}from"./heroui-core-eLNG0g6N.js";import{t as a}from"./FilterToggle-DdnQnoUp.js";import{a as o}from"./format-DIFvFv-X.js";import{i as s,n as c,t as l}from"./timeRange-B8OZze5q.js";var u=e(r(),1),d=i();function f(e){let t=Array.from(e),n=[],r=0,i=0;for(let e=t.length-1;e>=0;e--){let a=t[e];a>=`0`&&a<=`9`?n.unshift({key:`d${r++}`,digit:a.charCodeAt(0)-48}):n.unshift({key:`s${i++}`,char:a})}return n}var p=e=>(e%10+10)%10,m=e=>1-(1-e)**4,h=(e,t)=>{e.style.transform=`translateY(${-p(t)/11*100}%)`};function g({value:e,kind:t=`int`,duration:n=900,className:r}){let i=u.useMemo(()=>o(e,t),[e,t]),a=u.useMemo(()=>f(i),[i]),s=u.useRef(null),c=u.useRef(new Map),l=u.useRef(new Map),g=u.useRef(0),v=u.useRef(!0),y=u.useRef(!1),b=u.useRef(new Set),x=u.useRef(new Set),S=new Set(a.filter(e=>`digit`in e).map(e=>e.key));for(let e of S)y.current&&!x.current.has(e)&&b.current.add(e);for(let e of b.current)S.has(e)||b.current.delete(e);return x.current=S,u.useEffect(()=>{y.current=!0},[]),u.useEffect(()=>{e!==g.current&&(v.current=e>g.current),g.current=e;let t=window.matchMedia(`(prefers-reduced-motion: reduce)`).matches,r=new Set;for(let e of a){if(!(`digit`in e))continue;r.add(e.key);let n=c.current.get(e.key)??{pos:0,from:0,to:0},i=v.current?p(e.digit-n.pos):-p(n.pos-e.digit);n.from=n.pos,n.to=n.pos+i,t&&(n.pos=n.from=n.to),c.current.set(e.key,n)}for(let e of c.current.keys())r.has(e)||c.current.delete(e);let i=()=>{for(let[e,t]of c.current){let n=l.current.get(e);n&&h(n,t.pos)}};if(t)return i();let o=0,s=performance.now(),u=e=>{let t=Math.min(1,(e-s)/n),r=m(t);for(let e of c.current.values())e.pos=e.from+(e.to-e.from)*r;i(),t<1&&(o=requestAnimationFrame(u))};return o=requestAnimationFrame(u),()=>cancelAnimationFrame(o)},[a,e,n]),d.jsxs(d.Fragment,{children:[d.jsx(`style`,{href:`ui-number-ticker`,precedence:`default`,children:_}),d.jsxs(`span`,{ref:s,className:[`ui-nt`,r].filter(Boolean).join(` `),"aria-live":`polite`,children:[d.jsx(`span`,{className:`ui-nt__sr`,children:i}),d.jsx(`span`,{className:`ui-nt__track`,"aria-hidden":`true`,children:a.map(e=>`digit`in e?d.jsx(`span`,{className:`ui-nt__col`,"data-enter":b.current.has(e.key)||void 0,children:d.jsx(`span`,{className:`ui-nt__stack`,ref:t=>{if(t)return l.current.set(e.key,t),h(t,c.current.get(e.key)?.pos??0),()=>{l.current.get(e.key)===t&&l.current.delete(e.key)}},children:[0,1,2,3,4,5,6,7,8,9,0].map((e,t)=>d.jsx(`span`,{className:`ui-nt__cell`,children:e},t))})},e.key):d.jsx(`span`,{className:`ui-nt__static`,children:e.char},e.key))})]})]})}var _=`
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
`,v=t.slow*1e3,y=`cubic-bezier(0.22, 1, 0.36, 1)`;function b(e){e?.getAnimations().forEach(e=>e.cancel())}function x({id:e,children:t,className:r,busy:i=!1}){let a=u.useRef(null),o=u.useRef(null),s=u.useRef(null),c=u.useRef(e),l=u.useRef(null),f=u.useRef(0),[p,m]=u.useState(null);return u.useLayoutEffect(()=>{let t=a.current,r=o.current;if(!t||!r)return;let i=r.offsetHeight;if(c.current!==e){let a=l.current;if(c.current=e,a&&!n()&&!document.hidden&&a){m(a.innerHTML),b(r);let e=r.animate([{opacity:0,filter:`blur(8px)`,transform:`scale(0.985)`},{opacity:1,filter:`blur(0px)`,transform:`none`}],{duration:v,easing:y,fill:`both`});e.onfinish=()=>e.cancel();let n=t.hasAttribute(`data-busy`)?t.getBoundingClientRect().height:f.current;n>0&&Math.abs(n-i)>=1&&(t.style.transition=`none`,t.style.height=`${n}px`,t.offsetHeight,t.style.transition=`height ${v}ms ${y}`,t.style.height=`${i}px`)}else t&&(b(r),t.style.height=``,t.style.transition=``,m(null))}f.current=i,l.current=r.cloneNode(!0)},[e,t]),u.useLayoutEffect(()=>{let e=s.current;e&&p&&!n()&&(e.getAnimations().forEach(e=>e.cancel()),e.animate([{opacity:1,filter:`blur(0px)`,transform:`none`},{opacity:0,filter:`blur(8px)`,transform:`scale(1.015)`}],{duration:v*.8,easing:`ease-in`,fill:`both`}))},[p]),u.useEffect(()=>{if(!p)return;let e=a.current,t=window.setTimeout(()=>{b(o.current),b(s.current),e&&(e.style.height=``,e.style.transition=``),m(null)},v+40);return()=>window.clearTimeout(t)},[p]),d.jsxs(`div`,{ref:a,className:[`blur-x`,r].filter(Boolean).join(` `),"data-busy":p?``:void 0,"aria-busy":i||void 0,children:[d.jsx(`div`,{ref:o,className:`blur-x__layer`,children:t}),p?d.jsx(`div`,{ref:s,className:`blur-x__layer blur-x__layer--out`,"aria-hidden":`true`,inert:!0,dangerouslySetInnerHTML:{__html:p}}):null]})}var S={today:`statsWindowToday`,1:`statsWindow1h`,24:`statsWindow24h`,168:`statsWindow7d`,720:`statsWindow30d`,custom:`statsWindowCustom`};function C(e,t){if(e===`today`){let e=new Date;return e.setHours(0,0,0,0),{from:e.toISOString()}}if(e===`custom`){let e=l(t?.start),n=l(t?.end,!0);return e&&n?{from:e,to:n}:null}if(e===`720`){let e=new Date;return{from:new Date(e.getTime()-2592e6).toISOString(),to:e.toISOString()}}return{hours:Number(e)}}function w({value:e,onChange:t,custom:n,onCustomChange:r,onBusy:i,t:o}){return d.jsxs(d.Fragment,{children:[d.jsx(a,{value:e,onChange:a=>{let o=a;e!==o&&(o===`custom`&&!n?(i?.(),r(c())):(o!==`custom`||n)&&i?.(),t(o))},ariaLabel:o(`statsTraffic`),options:Object.keys(S).map(e=>({id:e,label:o(S[e])}))}),e===`custom`?d.jsx(s,{className:`w-[min(100%,24rem)]`,value:n,onChange:e=>{e&&(i?.(),r(e))},ariaLabel:o(`statsWindowCustom`),fromLabel:o(`logsTimeFrom`),toLabel:o(`logsTimeTo`)}):null]})}function T(e,t,n){let r=new URLSearchParams;for(let[t,n]of Object.entries(e))n&&r.set(t,n);let i=Date.parse(t),a=Date.parse(n);return Number.isFinite(i)&&Number.isFinite(a)&&(r.set(`from`,new Date(Math.floor(i/6e4)*6e4).toISOString()),r.set(`to`,new Date(Math.ceil(a/6e4)*6e4-6e4).toISOString())),`/logs?${r}`}export{x as a,C as i,w as n,g as o,S as r,T as t};