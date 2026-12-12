import{m as n,d as r,c,a2 as o,a as i,x as m,z as s,o as u,l as d}from"./index-ldGnrNGQ.js";/**
 * @license lucide-vue-next v0.577.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const f=n("arrow-down",[["path",{d:"M12 5v14",key:"s699le"}],["path",{d:"m19 12-7 7-7-7",key:"1idqje"}]]),v=["aria-valuenow","aria-valuemax"],h=r({__name:"Meter",props:{value:{},max:{},tone:{default:""},height:{default:6}},setup(a){const e=a,t=s(()=>e.max>0?Math.min(100,e.value/e.max*100):0),l=s(()=>e.tone||(t.value>=100?"bad":t.value>=90?"warn":""));return(x,p)=>(u(),c("div",{class:"meter",role:"meter","aria-valuenow":a.value,"aria-valuemin":0,"aria-valuemax":a.max,style:o({height:a.height+"px"})},[i("i",{class:m(l.value),style:o({width:t.value+"%"})},null,6)],12,v))}}),_=d(h,[["__scopeId","data-v-2ef63574"]]);export{f as A,_ as M};
