"use client";

import * as React from "react";

/**
 * 登录页左侧场景（自研 WebGL 实现，观感对齐 cyber.chainreactors.cn 的「星环 + 行星」：
 * 近黑天空、弯曲地平线、绯红地平光、行星表面的等高线地形、稀疏星点）。
 *
 * 不加载任何图片与三方脚本；WebGL 不可用时页面仍是纯黑底 + 品牌标，不报错。
 */

const VERT = `
attribute vec2 aPos;
void main() { gl_Position = vec4(aPos, 0.0, 1.0); }
`;

const FRAG = `
precision highp float;
uniform vec2 uRes;
uniform float uTime;

float hash(vec2 p) { return fract(sin(dot(p, vec2(127.1, 311.7))) * 43758.5453123); }

float vnoise(vec2 p) {
  vec2 i = floor(p), f = fract(p);
  f = f * f * (3.0 - 2.0 * f);
  float a = hash(i), b = hash(i + vec2(1.0, 0.0));
  float c = hash(i + vec2(0.0, 1.0)), d = hash(i + vec2(1.0, 1.0));
  return mix(mix(a, b, f.x), mix(c, d, f.x), f.y);
}

float fbm(vec2 p) {
  float s = 0.0, a = 0.5;
  for (int i = 0; i < 5; i++) { s += a * vnoise(p); p *= 2.07; a *= 0.5; }
  return s;
}

void main() {
  vec2 res = uRes;
  vec2 p = (gl_FragCoord.xy - 0.5 * res) / res.y;
  float t = uTime;

  // ── 天空：上黑下微亮的冷灰渐变 ────────────────────────────────────────
  float sky = smoothstep(0.65, -0.55, p.y);
  vec3 col = mix(vec3(0.014, 0.017, 0.026), vec3(0.038, 0.043, 0.058), sky * 0.9);
  col += vec3(0.02, 0.006, 0.008) * smoothstep(0.1, -0.9, p.y);

  // ── 星点：圆点、极慢闪烁 ──────────────────────────────────────────────
  vec2 gc = gl_FragCoord.xy / res.y * 120.0;
  vec2 idc = floor(gc), fr = fract(gc) - 0.5;
  float rh = hash(idc);
  float rad = 0.05 + 0.09 * hash(idc + 7.3);
  float dotm = smoothstep(rad, 0.0, length(fr));
  float tw = 0.5 + 0.5 * sin(t * 0.9 + rh * 6.283);
  col += vec3(0.82, 0.86, 0.95) * step(0.55, rh) * dotm * tw * (0.4 + 0.8 * hash(idc + 2.1));

  // ── 行星：球心在下方，屏幕上沿是一条弧 ────────────────────────────────
  vec2 sc = vec2(0.0, -2.35);
  float R = 2.0;
  vec2 rel = p - sc;
  float dl = length(rel);
  float dp = dl - R;                       // >0 天空侧，<0 行星内
  float surf = smoothstep(0.004, -0.006, dp);

  // 行星本体：靠近地平线略亮（环境光）
  vec3 planet = vec3(0.016, 0.018, 0.024) + vec3(0.055, 0.060, 0.072) * smoothstep(-0.42, 0.0, dp);
  col = mix(col, planet, surf);

  // 地形等高线：用 fbm 造起伏，取 fract 的窄带当线
  vec2 tq = p * vec2(3.4, 4.2) + vec2(t * 0.008, 0.0);
  float hgt = fbm(tq + fbm(tq * 0.6) * 0.8);
  float band = abs(fract(hgt * 9.0 + dp * 1.2) - 0.5);
  float line = smoothstep(0.085, 0.0, band);
  col += vec3(0.74, 0.80, 0.90) * line * surf * 0.30;

  // 更细一层等高线，制造"地图刻度"的密度
  float band2 = abs(fract(hgt * 26.0) - 0.5);
  col += vec3(0.66, 0.72, 0.82) * smoothstep(0.05, 0.0, band2) * surf * 0.07;

  // ── 地平光：贴着弧线的一道白，外面裹一层绯红 ──────────────────────────
  float edge = exp(-abs(dp) * 90.0);
  float haloR = exp(-abs(dp) * 3.2) * smoothstep(-0.02, -0.55, p.y);
  col += vec3(1.0, 0.95, 0.92) * edge * 0.55;
  col += vec3(1.0, 0.30, 0.26) * haloR * 0.22;
  col += vec3(1.0, 0.18, 0.16) * exp(-abs(dp) * 2.30) * smoothstep(0.0, -0.30, p.y) * 0.20;

  // ── 暗角 ──────────────────────────────────────────────────────────────
  float vig = 1.0 - 0.45 * smoothstep(0.55, 1.35, length(p * vec2(0.85, 1.0)));
  col *= vig;

  // 抖动，压掉大面积暗部的色带
  col += (hash(gl_FragCoord.xy + fract(t) * 32.0) - 0.5) * 0.010;

  gl_FragColor = vec4(max(col, 0.0), 1.0);
}
`;

export function LoginScene() {
  const ref = React.useRef<HTMLCanvasElement | null>(null);

  React.useEffect(() => {
    const canvas = ref.current;
    if (!canvas) return;
    const gl = (canvas.getContext("webgl2", { antialias: false, alpha: false }) ||
      canvas.getContext("webgl", { antialias: false, alpha: false })) as WebGL2RenderingContext | null;
    if (!gl) return;

    const compile = (type: number, src: string) => {
      const s = gl.createShader(type)!;
      gl.shaderSource(s, src);
      gl.compileShader(s);
      if (!gl.getShaderParameter(s, gl.COMPILE_STATUS)) {
        console.warn("[login-scene]", gl.getShaderInfoLog(s));
        return null;
      }
      return s;
    };
    const vs = compile(gl.VERTEX_SHADER, VERT);
    const fs = compile(gl.FRAGMENT_SHADER, FRAG);
    if (!vs || !fs) return;

    const prog = gl.createProgram()!;
    gl.attachShader(prog, vs);
    gl.attachShader(prog, fs);
    gl.linkProgram(prog);
    if (!gl.getProgramParameter(prog, gl.LINK_STATUS)) return;
    gl.useProgram(prog);

    const buf = gl.createBuffer();
    gl.bindBuffer(gl.ARRAY_BUFFER, buf);
    gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 3, -1, -1, 3]), gl.STATIC_DRAW);
    const aPos = gl.getAttribLocation(prog, "aPos");
    gl.enableVertexAttribArray(aPos);
    gl.vertexAttribPointer(aPos, 2, gl.FLOAT, false, 0, 0);

    const uRes = gl.getUniformLocation(prog, "uRes");
    const uTime = gl.getUniformLocation(prog, "uTime");

    const resize = () => {
      const dpr = Math.min(window.devicePixelRatio || 1, 1.5);
      const w = Math.max(1, Math.floor(canvas.clientWidth * dpr));
      const h = Math.max(1, Math.floor(canvas.clientHeight * dpr));
      if (canvas.width !== w || canvas.height !== h) {
        canvas.width = w;
        canvas.height = h;
      }
      gl.viewport(0, 0, w, h);
      gl.uniform2f(uRes, w, h);
    };

    const reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    const t0 = performance.now();
    let raf = 0;

    const draw = (now: number) => {
      resize();
      gl.uniform1f(uTime, (now - t0) / 1000);
      gl.drawArrays(gl.TRIANGLES, 0, 3);
    };
    const loop = (now: number) => {
      draw(now);
      raf = requestAnimationFrame(loop);
    };

    if (reduce) draw(t0 + 800);
    else raf = requestAnimationFrame(loop);

    const onVis = () => {
      if (reduce) return;
      if (document.hidden) {
        cancelAnimationFrame(raf);
        raf = 0;
      } else if (!raf) raf = requestAnimationFrame(loop);
    };
    document.addEventListener("visibilitychange", onVis);
    window.addEventListener("resize", resize);

    return () => {
      cancelAnimationFrame(raf);
      document.removeEventListener("visibilitychange", onVis);
      window.removeEventListener("resize", resize);
      gl.deleteProgram(prog);
      gl.deleteShader(vs);
      gl.deleteShader(fs);
      gl.deleteBuffer(buf);
    };
  }, []);

  return <canvas ref={ref} aria-hidden className="pointer-events-none absolute inset-0 h-full w-full" />;
}
