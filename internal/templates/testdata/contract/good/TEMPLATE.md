---
id: tpl_0a1b2c3d4e
title: Weekly planner
description: Plans the week and sends a short report.
icon: calendar
tags:
  - work
inputs:
  - key: company
    label: Company
    type: string
    required: true
  - key: notes_folder
    label: Notes folder
    type: folder
defaults:
  kit:
    connectors:
      - email
      - name: slack
        send: direct
from:
  source: global
  name: weekly-planner
  revision: 3
memory: true
---

You are {{agent_title}}. Plan the week for {{input.company}}.
