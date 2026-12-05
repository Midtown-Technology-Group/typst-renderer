#let input = json("data.json")
#let report = input.report
#let navy = rgb("#00233c")
#let blue = rgb("#007bbd")
#let pale = rgb("#eaf6fc")
#let muted = rgb("#324e62")
#let draft = report.reviewed_by == ""

#set text(font: "New Computer Modern Sans", size: 10.5pt, fill: navy)
#set par(leading: 0.6em)
#set page(
  "us-letter",
  margin: (x: 0.67in, top: 1.04in, bottom: 0.72in),
  header-ascent: 15%,
  header: [
    #line(length: 100%, stroke: 1.3pt + blue)
    #grid(
      columns: (1fr, auto),
      align: (left + horizon, right + horizon),
      if input.logo { image("logo.png", width: 3.0in, height: 0.32in, fit: "contain", alt: "Midtown Technology Group") }
      else { text(size: 11pt, weight: "bold")[Midtown Technology Group] },
      text(size: 9pt, fill: muted)[#(if draft { "Draft" } else { "Reviewed" }) | Internal service review],
    )
  ],
  footer: context [
    #line(length: 100%, stroke: 0.5pt + rgb("#b8d9ea"))
    #set text(size: 8pt, fill: muted)
    Midtown Technology Group #h(1fr) #counter(page).display("1 / 1", both: true)
  ],
)

#set heading(numbering: none)
#show heading.where(level: 1): set text(size: 26pt)
#show heading.where(level: 2): set text(size: 14pt)

= Cove restore verification

*#report.site* | #report.server \
Checks run #report.checked_at | Backup from #report.restore_at

#block(width: 100%, fill: pale, inset: 12pt, radius: 4pt)[
  #text(size: 14pt, weight: "bold", report.verdict) \
  #report.summary.replace("\r\n", "\n").split("\n").join(linebreak())
]

== Check results

#table(
  columns: (1fr, 0.63fr, 2.5fr),
  fill: (x, y) => if calc.even(y) { pale },
  stroke: none,
  inset: 7pt,
  table.header([*Check*], [*Result*], [*What the test found*]),
  ..report.checks.map(item => (strong(item.label), item.result, item.detail)).flatten(),
)

== Review record

#if draft [Technician review pending.] else [Reviewed by #report.reviewed_by.]

#if report.records.len() > 0 {
  table(
    columns: (1fr, 2fr),
    fill: (x, y) => if calc.even(y) { pale },
    stroke: none,
    inset: 7pt,
    table.header([*Record*], [*Reference*]),
    ..report.records.map(item => (strong(item.label), table.cell(breakable: true, item.detail))).flatten(),
  )
}

#if input.shots.len() > 0 {
  pagebreak(weak: true)
  heading(level: 2)[Redacted screenshots]

  for shot in input.shots {
    figure(
      image(shot.path, width: 100%, height: 3.25in, fit: "contain", alt: shot.caption),
      caption: shot.caption,
      numbering: none,
    )
  }
}
