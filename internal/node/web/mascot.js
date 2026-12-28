// Protogen-administrator. Wizjer pokazuje prawdziwy stan sieci.
const C = {ok:'#46e0d2',sync:'#46e0d2',slow:'#ffb454',off:'#ff5d6c',risk:'#ff5d6c',empty:'#8e94ab'};
const EYES = {
 ok:'<path d="M68 96q13-19 26 0M126 96q13-19 26 0"/>',
 sync:'<path d="M70 86h22v12H70zM128 86h22v12h-22z"/><path d="M75 92h12M133 92h12" stroke-width="5"/>',
 slow:'<path d="M69 93h24M127 93h24"/>',
 off:'<path d="m71 83 20 18M91 83 71 101"/><circle cx="139" cy="92" r="10"/>',
 risk:'<path d="M81 78v15M139 78v15"/><path d="M81 102v.1M139 102v.1" stroke-width="8"/>',
 empty:'<path d="M73 86q8-10 15 0 0 6-7 9M131 86q8-10 15 0 0 6-7 9"/><path d="M81 104v.1M139 104v.1" stroke-width="6"/>'};
const MOUTH = {
 ok:'<path d="m88 121 7 6 7-6 8 6 8-6 7 6 7-6"/>', sync:'<path d="M88 124h44" stroke-dasharray="6 6"/>',
 slow:'<path d="M94 125h32"/>', off:'<path d="m90 128 7-6 7 6 6-6 6 6 7-6 7 6"/>',
 risk:'<path d="M98 121h24v8H98z"/>', empty:'<path d="M98 126q12-7 24 0"/>'};
export function mascot(s){const c=C[s]||C.ok;return `<svg viewBox="0 0 220 236" role="img" aria-label="Protogen-administrator">
<g class="bob"><path d="M58 60C40 44 34 22 39 6c18 6 34 18 42 36M162 60c18-16 24-38 19-54-18 6-34 18-42 36" fill="#3a4058" stroke="#0c0d13" stroke-width="3"/>
<path d="M58 48c-8-10-11-21-10-30 10 5 18 12 23 22M162 48c8-10 11-21 10-30-10 5-18 12-23 22" fill="${c}" opacity=".75"/>
<path d="M84 34 92 14l10 13 9-17 9 17 11-12 5 20z" fill="#59607d"/>
<path d="M110 30c42 0 68 25 68 62 0 38-32 66-68 66S42 130 42 92c0-37 26-62 68-62z" fill="#dfe3f0"/>
<path d="M110 30c42 0 68 25 68 62 0 38-32 66-68 66 30-6 52-32 52-66 0-33-20-57-52-62z" fill="#b4bacd"/>
<path d="M54 90c0-27 24-42 56-42s56 15 56 42c0 32-27 57-56 57S54 122 54 90z" fill="#06070b" stroke="#2c3146" stroke-width="3"/>
<path d="M66 74c8-12 22-17 38-18" fill="none" stroke="#fff" stroke-opacity=".16" stroke-width="5" stroke-linecap="round"/>
<g fill="none" stroke="${c}" stroke-width="6" stroke-linecap="round" stroke-linejoin="round" style="filter:drop-shadow(0 0 5px ${c})"><g class="blink">${EYES[s]||EYES.ok}</g><g stroke-width="4">${MOUTH[s]||MOUTH.ok}</g></g>
<circle cx="42" cy="96" r="15" fill="#59607d" stroke="#0c0d13" stroke-width="3"/><circle cx="42" cy="96" r="7" fill="${c}"/><circle cx="178" cy="96" r="15" fill="#454b66" stroke="#0c0d13" stroke-width="3"/><circle cx="178" cy="96" r="7" fill="${c}"/></g>
<path d="M40 236c0-46 22-72 44-78 8 12 44 12 52 0 22 6 44 32 44 78z" fill="#20243a" stroke="#0c0d13" stroke-width="3"/>
<path d="M84 158c8 14 44 14 52 0l8 8c-10 20-58 20-68 0z" fill="#2c3250"/>
<path d="M92 176v26M128 176v20" stroke="#8e94ab" stroke-width="3" stroke-linecap="round"/>
<path d="M128 178 143 206" stroke="${c}" stroke-width="2"/><rect x="130" y="204" width="28" height="22" rx="3" fill="#eceef6"/><rect x="134" y="208" width="8" height="9" rx="1" fill="#59607d"/><path d="M145 210h9M145 215h9M134 221h20" stroke="#59607d" stroke-width="2"/>
<path d="M56 236c-6-22 20-22 14-38-4-10-18-6-16 4" fill="none" stroke="${c}" stroke-width="4" stroke-linecap="round"/><path d="M47 200h13v11H47z" fill="#eceef6"/><path d="M50 200v-4M53.500 200v-4M57 200v-4" stroke="#ffb454" stroke-width="2"/></svg>`}
