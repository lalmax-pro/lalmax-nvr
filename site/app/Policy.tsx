import type { ReactNode } from "react";
import styles from "./policy.module.css";

const base = process.env.NEXT_PUBLIC_BASE_PATH ?? "";
const titles = { terms: "用户协议", privacy: "隐私政策" };

export function Contact() {
  return <a href="mailto:zkevindev@gmail.com">zkevindev@gmail.com</a>;
}

type DocumentProps = {
  name: keyof typeof titles;
  intro: ReactNode;
  sections: { id: string; title: string; body: ReactNode }[];
};

export default function Policy({ name, intro, sections }: DocumentProps) {
  const other = name === "terms" ? "privacy" : "terms";
  return (
    <main className={styles.document}>
      <nav className="nav wrap" aria-label="网站导航">
        <a className="brand" href={`${base}/`} aria-label="lalmax-nvr 首页">
          <span className="brand-mark" aria-hidden="true"><i /><i /><i /></span>
          <span>lalmax<span className="brand-accent">-nvr</span></span>
        </a>
        <a href={`${base}/${other}/`}>{titles[other]}</a>
      </nav>
      <div className={`wrap ${styles.layout}`}>
        <header>
          <h1>{titles[name]}</h1>
          <p className={styles.date}>生效日期　<time dateTime="2026-12-29">2026 年 12 月 29 日</time></p>
          {intro}
        </header>
        <nav aria-label="本页目录" className={styles.contents}>
          <strong>本页目录</strong>
          {sections.map(({ id, title }) => <a key={id} href={`#${id}`}>{title}</a>)}
        </nav>
        <article>
          {sections.map(({ id, title, body }) => (
            <section key={id} id={id}>
              <h2>{title}</h2>
              {body}
            </section>
          ))}
        </article>
      </div>
      <footer className="footer wrap">
        <a href={`${base}/`}>返回产品首页</a>
        <a href={`${base}/${other}/`}>{titles[other]}</a>
      </footer>
    </main>
  );
}
