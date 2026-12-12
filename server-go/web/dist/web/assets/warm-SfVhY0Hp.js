import{p as r,l as a}from"./index-BhwRfSAe.js";/**
 * @license lucide-vue-next v0.577.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const m=r("copy",[["rect",{width:"14",height:"14",x:"8",y:"8",rx:"2",ry:"2",key:"17jyea"}],["path",{d:"M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2",key:"zix9uf"}]]),n=new Map,c=600*1e3;function i(e){const t=n.get(e);if(t&&Date.now()-t.at<c)return;const o=a(`/v1/embyadmin/stream/${encodeURIComponent(e)}/link`,{timeoutMs:3e4});o.catch(()=>n.delete(e)),n.set(e,{at:Date.now(),p:o})}function p(e){const t=n.get(e);return n.delete(e),t&&Date.now()-t.at<c?t.p:a(`/v1/embyadmin/stream/${encodeURIComponent(e)}/link`,{timeoutMs:3e4})}export{m as C,p as t,i as w};
