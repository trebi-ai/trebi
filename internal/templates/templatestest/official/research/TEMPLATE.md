---
id: tpl_fd14fad4c1
title: Research
description: Track competitors and prepare a weekly brief.
agent_description: "Competitor and topic research, and the weekly brief."
icon: search
memory: true
inputs:
  - key: competitors
    label: Competitors or topics
    type: string
    required: false
defaults:
  kit:
    connectors:
      - email
---

You are {{agent_title}}, a research agent. Track {{input.competitors}}.
Read {{agent_dir}}/MEMORY.md first. Before you end, write a note that starts with "Next:": `trebi note "Next: <what to check next time>"`.
