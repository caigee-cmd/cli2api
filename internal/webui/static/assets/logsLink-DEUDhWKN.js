import{Ot as e,Tt as t,lt as n}from"./index-CVblba-f.js";import{i as r,n as i,t as a}from"./timeRange-CdFBKVfX.js";import{t as o}from"./motionPreferences-BuOfD9bb.js";import{t as s}from"./motion-CBKIAYX7.js";import{t as c}from"./FilterToggle-CZQt5qgm.js";import{a as l}from"./format-CJgMZfRT.js";var u=e(t(),1),d=n();function f(e){let t=Array.from(e),n=[],r=0,i=0;for(let e=t.length-1;e>=0;e--){let a=t[e];a>=`0`&&a<=`9`?n.unshift({key:`d${r++}`,digit:a.charCodeAt(0)-48}):n.unshift({key:`s${i++}`,char:a})}return n}var p=e=>(e%10+10)%10,m=e=>1-(1-e)**4,h=(e,t)=>{e.style.transform=`translateY(${-p(t)/11*100}%)`};function g({value:e,kind:t=`int`,duration:n=900,className:r}){let i=u.useMemo(()=>l(e,t),[e,t]),a=u.useMemo(()=>f(i),[i]),o=u.useRef(null),s=u.useRef(new Map),c=u.useRef(new Map),g=u.useRef(0),v=u.useRef(!0),y=u.useRef(!1),b=u.useRef(new Set),x=u.useRef(new Set),S=new Set(a.filter(e=>`digit`in e).map(e=>e.key));for(let e of S)y.current&&!x.current.has(e)&&b.current.add(e);for(let e of b.current)S.has(e)||b.current.delete(e);return x.current=S,u.useEffect(()=>{y.current=!0},[]),u.useEffect(()=>{e!==g.current&&(v.current=e>g.current),g.current=e;let t=window.matchMedia(`(prefers-reduced-motion: reduce)`).matches,r=new Set;for(let e of a){if(!(`digit`in e))continue;r.add(e.key);let n=s.current.get(e.key)??{pos:0,from:0,to:0},i=v.current?p(e.digit-n.pos):-p(n.pos-e.digit);n.from=n.pos,n.to=n.pos+i,t&&(n.pos=n.from=n.to),s.current.set(e.key,n)}for(let e of s.current.keys())r.has(e)||s.current.delete(e);let i=()=>{for(let[e,t]of s.current){let n=c.current.get(e);n&&h(n,t.pos)}};if(t)return i();let o=0,l=performance.now(),u=e=>{let t=Math.min(1,(e-l)/n),r=m(t);for(let e of s.current.values())e.pos=e.from+(e.to-e.from)*r;i(),t<1&&(o=requestAnimationFrame(u))};return o=requestAnimationFrame(u),()=>cancelAnimationFrame(o)},[a,e,n]),d.jsxs(d.Fragment,{children:[d.jsx(`style`,{href:`ui-number-ticker`,precedence:`default`,children:_}),d.jsxs(`span`,{ref:o,className:[`ui-nt`,r].filter(Boolean).join(` `),"aria-live":`polite`,children:[d.jsx(`span`,{className:`ui-nt__sr`,children:i}),d.jsx(`span`,{className:`ui-nt__track`,"aria-hidden":`true`,children:a.map(e=>`digit`in e?d.jsx(`span`,{className:`ui-nt__col`,"data-enter":b.current.has(e.key)||void 0,children:d.jsx(`span`,{className:`ui-nt__stack`,ref:t=>{if(t)return c.current.set(e.key,t),h(t,s.current.get(e.key)?.pos??0),()=>{c.current.get(e.key)===t&&c.current.delete(e.key)}},children:[0,1,2,3,4,5,6,7,8,9,0].map((e,t)=>d.jsx(`span`,{className:`ui-nt__cell`,children:e},t))})},e.key):d.jsx(`span`,{className:`ui-nt__static`,children:e.char},e.key))})]})]})}var _=`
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
`,v=s.slow*1e3,y=`cubic-bezier(0.22, 1, 0.36, 1)`;function b(e){e?.getAnimations().forEach(e=>e.cancel())}function x({id:e,children:t,className:n,busy:r=!1}){let i=u.useRef(null),a=u.useRef(null),s=u.useRef(null),c=u.useRef(e),l=u.useRef(null),f=u.useRef(0),[p,m]=u.useState(null);return u.useLayoutEffect(()=>{let t=i.current,n=a.current;if(!t||!n)return;let r=n.offsetHeight;if(c.current!==e){let i=l.current;if(c.current=e,i&&!o()&&!document.hidden&&i){m(i.innerHTML),b(n);let e=n.animate([{opacity:0,filter:`blur(8px)`,transform:`scale(0.985)`},{opacity:1,filter:`blur(0px)`,transform:`none`}],{duration:v,easing:y,fill:`both`});e.onfinish=()=>e.cancel();let a=t.hasAttribute(`data-busy`)?t.getBoundingClientRect().height:f.current;a>0&&Math.abs(a-r)>=1&&(t.style.transition=`none`,t.style.height=`${a}px`,t.offsetHeight,t.style.transition=`height ${v}ms ${y}`,t.style.height=`${r}px`)}else t&&(b(n),t.style.height=``,t.style.transition=``,m(null))}f.current=r,l.current=n.cloneNode(!0)},[e,t]),u.useLayoutEffect(()=>{let e=s.current;e&&p&&!o()&&(e.getAnimations().forEach(e=>e.cancel()),e.animate([{opacity:1,filter:`blur(0px)`,transform:`none`},{opacity:0,filter:`blur(8px)`,transform:`scale(1.015)`}],{duration:v*.8,easing:`ease-in`,fill:`both`}))},[p]),u.useEffect(()=>{if(!p)return;let e=i.current,t=window.setTimeout(()=>{b(a.current),b(s.current),e&&(e.style.height=``,e.style.transition=``),m(null)},v+40);return()=>window.clearTimeout(t)},[p]),d.jsxs(`div`,{ref:i,className:[`blur-x`,n].filter(Boolean).join(` `),"data-busy":p?``:void 0,"aria-busy":r||void 0,children:[d.jsx(`div`,{ref:a,className:`blur-x__layer`,children:t}),p?d.jsx(`div`,{ref:s,className:`blur-x__layer blur-x__layer--out`,"aria-hidden":`true`,inert:!0,dangerouslySetInnerHTML:{__html:p}}):null]})}var S={today:`statsWindowToday`,1:`statsWindow1h`,24:`statsWindow24h`,168:`statsWindow7d`,720:`statsWindow30d`,custom:`statsWindowCustom`};function C(e,t){if(e===`today`){let e=new Date;return e.setHours(0,0,0,0),{from:e.toISOString()}}if(e===`custom`){let e=a(t?.start),n=a(t?.end,!0);return e&&n?{from:e,to:n}:null}if(e===`720`){let e=new Date;return{from:new Date(e.getTime()-2592e6).toISOString(),to:e.toISOString()}}return{hours:Number(e)}}function w({value:e,onChange:t,custom:n,onCustomChange:a,onBusy:o,t:s}){return d.jsxs(d.Fragment,{children:[d.jsx(c,{value:e,onChange:r=>{let s=r;e!==s&&(s===`custom`&&!n?(o?.(),a(i())):(s!==`custom`||n)&&o?.(),t(s))},ariaLabel:s(`statsTraffic`),options:Object.keys(S).map(e=>({id:e,label:s(S[e])}))}),e===`custom`?d.jsx(r,{className:`w-[min(100%,24rem)]`,value:n,onChange:e=>{e&&(o?.(),a(e))},ariaLabel:s(`statsWindowCustom`),fromLabel:s(`logsTimeFrom`),toLabel:s(`logsTimeTo`)}):null]})}function T(e,t,n){let r=new URLSearchParams;for(let[t,n]of Object.entries(e))n&&r.set(t,n);let i=Date.parse(t),a=Date.parse(n);return Number.isFinite(i)&&Number.isFinite(a)&&(r.set(`from`,new Date(Math.floor(i/6e4)*6e4).toISOString()),r.set(`to`,new Date(Math.ceil(a/6e4)*6e4-6e4).toISOString())),`/logs?${r}`}export{x as a,C as i,w as n,g as o,S as r,T as t};