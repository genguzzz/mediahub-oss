import{m,d as k,o as t,c as s,x as n,F as y,r as _,a as l,f as o,e as c,X as u,y as i,t as B,l as f}from"./index-Bb4nSDpc.js";import{C as h}from"./check-BLFY9ncs.js";import{L}from"./loader-BH1bqnFg.js";/**
 * @license lucide-vue-next v0.577.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const E=m("ban",[["circle",{cx:"12",cy:"12",r:"10",key:"1mglay"}],["path",{d:"M4.929 4.929 19.07 19.071",key:"196cmz"}]]),b=["title"],g={class:"node"},x={class:"lb"},z=k({__name:"StepBar",props:{steps:{},compact:{type:Boolean}},setup(a){const p={done:"已完成",active:"进行中",pending:"等待",error:"失败",skipped:"跳过"};return(C,S)=>{var r;return(r=a.steps)!=null&&r.length?(t(),s("ol",{key:0,class:n(["sb",{compact:a.compact}])},[(t(!0),s(y,null,_(a.steps,(e,d)=>(t(),s("li",{key:e.key||d,class:n(e.state),title:`${e.label}：${p[e.state]||e.state}${e.last?`
${e.last}`:""}`},[l("span",g,[e.state==="done"?(t(),o(c(h),{key:0,size:11,"stroke-width":3})):e.state==="error"?(t(),o(c(u),{key:1,size:11,"stroke-width":3})):e.state==="active"?(t(),o(c(L),{key:2,size:11,class:"spin-ic"})):i("",!0)]),l("span",x,B(e.label),1)],10,b))),128))],2)):i("",!0)}}}),F=f(z,[["__scopeId","data-v-1ea68f6a"]]);export{E as B,F as S};
